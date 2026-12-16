package inference

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
)

// recorder uploads by recording the files and returning numbered IDs.
type recorder struct {
	uploaded []File
}

func (r *recorder) upload(f File) (uuid.UUID, error) {
	r.uploaded = append(r.uploaded, f)
	return uuid.NewSHA1(uuid.Nil, []byte(f.Ref)), nil
}

func noDefault(string) (string, error) { return "", errors.New("no default wanted") }

func bodyJSON(t *testing.T, v any) map[string]any {
	t.Helper()

	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}

	return m
}

var yeti = Input{
	Node: "entity.yeti", Kind: "entity", EntityType: "character", Prompt: "a white yeti with two curled horns",
	Views: map[string]string{"front": "sha256:front"},
	Files: []File{{Ref: "sha256:front", Size: 10, MediaType: "image/png"}},
}

func TestBuildAnImageFromAnEntity(t *testing.T) {
	rec := &recorder{}
	req := Request{
		Node: "asset.key_art", Recipe: "image.key_art", Prompt: "the yeti at the festival gate",
		Params: map[string]any{"model": "flux-dev", "width": 1024},
		Inputs: []Input{yeti},
	}

	out, err := Build(req, Config{Session: "orc"}, rec.upload, noDefault)
	if err != nil {
		t.Fatal(err)
	}

	body := bodyJSON(t, out)
	if body["base_model_id"] != "flux-dev" || body["modality"] != "image" || body["width"] != 1024.0 || body["batch_size"] != 1.0 || body["session_name"] != "orc" {
		t.Errorf("body = %v", body)
	}
	if body["prompt"] != "the yeti at the festival gate. a white yeti with two curled horns" {
		t.Errorf("prompt = %q", body["prompt"])
	}

	guidance := body["guidance_files"].([]any)
	if len(guidance) != 1 || guidance[0].(map[string]any)["type"] != "reference_image" {
		t.Errorf("guidance = %v", guidance)
	}
	if len(rec.uploaded) != 1 || rec.uploaded[0].Ref != "sha256:front" {
		t.Errorf("uploaded = %v", rec.uploaded)
	}
}

func TestBuildAVideoFromAnUpstreamImage(t *testing.T) {
	rec := &recorder{}
	req := Request{
		Node: "asset.hero_clip", Recipe: "video.image_to_video",
		Params: map[string]any{"duration": "6s"},
		Inputs: []Input{{Node: "asset.key_art", Kind: "asset", Refs: []string{"sha256:art"}, Files: []File{{Ref: "sha256:art", Size: 5, MediaType: "image/png"}}}},
	}

	out, err := Build(req, Config{Models: map[string]string{"video": "kling-2"}}, rec.upload, noDefault)
	if err != nil {
		t.Fatal(err)
	}

	body := bodyJSON(t, out)
	if body["base_model_id"] != "kling-2" || body["duration_seconds"] != 6.0 {
		t.Errorf("body = %v", body)
	}
	if g := body["guidance_files"].([]any); g[0].(map[string]any)["type"] != "first_frame" {
		t.Errorf("guidance = %v", g)
	}
}

func TestBuildSpeechFromCopy(t *testing.T) {
	req := Request{
		Node: "asset.vo[de]", Recipe: "audio.tts",
		Inputs: []Input{{Node: "copy.tagline[de]", Kind: "copy", Text: "Das Fest beginnt"}},
	}

	out, err := Build(req, Config{}, (&recorder{}).upload, func(m string) (string, error) { return "eleven-v3", nil })
	if err != nil {
		t.Fatal(err)
	}

	body := bodyJSON(t, out)
	if body["prompt"] != "Das Fest beginnt" || body["base_model_id"] != "eleven-v3" || body["modality"] != "audio" {
		t.Errorf("body = %v", body)
	}
}

func TestBuildRejects(t *testing.T) {
	cases := map[string]struct {
		req  Request
		want string
	}{
		"unknown recipe":   {Request{Recipe: "text.poem"}, "image.*, video.*, audio.* and 3d.*"},
		"unknown param":    {Request{Recipe: "image.x", Params: map[string]any{"model": "m", "shade": "red"}}, `unknown field "shade"`},
		"bad duration":     {Request{Recipe: "video.x", Params: map[string]any{"model": "m", "duration": "long"}}, "must be seconds"},
		"undescribed file": {Request{Recipe: "image.x", Params: map[string]any{"model": "m"}, Inputs: []Input{{Node: "asset.a", Kind: "asset", Refs: []string{"sha256:x"}}}}, ""},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Build(tc.req, Config{}, (&recorder{}).upload, noDefault)
			if tc.want == "" {
				// An asset output orc did not describe is skipped, not uploaded blind.
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}

			var inputErr *InputError
			if !errors.As(err, &inputErr) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want an InputError mentioning %q", err, tc.want)
			}
			if c := Classify(err); c.Code != CodeInvalidInput {
				t.Errorf("classified as %s", c.Code)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		err       error
		code      string
		retryable bool
	}{
		{&layer.Error{Status: 401}, CodeUnauthorized, false},
		{&layer.Error{Status: 429, RetryAfter: 3e9}, CodeRateLimited, true},
		{&layer.Error{Status: 503}, CodeUnavailable, true},
		{&layer.Error{Status: 422}, CodeInvalidInput, false},
		{&layer.RunError{Status: "failed", Code: "INSUFFICIENT_BALANCE"}, CodeRejected, false},
		{&layer.RunError{Status: "failed", Code: "BALANCE_UNAVAILABLE"}, CodeUnavailable, true},
		{&layer.RunError{Status: "failed", Code: "CONTENT_POLICY_VIOLATION"}, CodeRejected, false},
		{errors.New("boom"), CodeInternal, false},
	}

	for _, tc := range cases {
		c := Classify(tc.err)
		if c.Code != tc.code || c.Retryable != tc.retryable {
			t.Errorf("Classify(%v) = %s retryable=%v, want %s retryable=%v", tc.err, c.Code, c.Retryable, tc.code, tc.retryable)
		}
	}

	if c := Classify(&layer.Error{Status: 429, RetryAfter: 3e9}); c.RetryAfterMS != 3000 {
		t.Errorf("RetryAfterMS = %d", c.RetryAfterMS)
	}
}

func TestCheckPrice(t *testing.T) {
	if err := CheckPrice("flux-dev", 1.2, 25); err != nil {
		t.Errorf("a run under the limit: %v", err)
	}
	if err := CheckPrice("flux-dev", 25, 25); err != nil {
		t.Errorf("a run at the limit: %v", err)
	}

	err := CheckPrice("seedance-v2.5", 98.2, 25)
	if err == nil || !strings.Contains(err.Error(), "seedance-v2.5 is estimated at 98.20 CU") || !strings.Contains(err.Error(), "max_creative_units (25)") {
		t.Fatalf("err = %v", err)
	}
	if c := Classify(err); c.Code != CodeInvalidInput || c.Retryable {
		t.Errorf("classified as %+v", c)
	}
}
