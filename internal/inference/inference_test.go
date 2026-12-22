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

// setRecorder answers reference set lookups with IDs from the entity key.
type setRecorder struct {
	entities []Entity
}

func (r *setRecorder) set(e Entity) (uuid.UUID, error) {
	r.entities = append(r.entities, e)
	return uuid.NewSHA1(uuid.Nil, []byte(e.Key)), nil
}

func noSets(Entity) (uuid.UUID, error) { return uuid.Nil, errors.New("no reference set wanted") }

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

	sets := &setRecorder{}
	out, err := Build(req, Config{Session: "orc"}, rec.upload, sets.set, noDefault)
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

	// The yeti is its reference set, not files uploaded with the run.
	refSets := body["reference_sets"].([]any)
	if len(refSets) != 1 || refSets[0].(map[string]any)["set_id"] == "" {
		t.Errorf("reference sets = %v", refSets)
	}
	if len(sets.entities) != 1 || sets.entities[0].Category != "character" || sets.entities[0].Files[0].Ref != "sha256:front" {
		t.Errorf("entities = %+v", sets.entities)
	}
	if _, ok := body["guidance_files"]; ok || len(rec.uploaded) != 0 {
		t.Errorf("guidance = %v, uploaded = %v", body["guidance_files"], rec.uploaded)
	}
}

// The asset's own model wins, then the one the project's route names, then the
// plugin's config, then Layer's recommendation.
func TestBuildPicksTheModel(t *testing.T) {
	config := map[string]string{"image": "from-config"}
	params := map[string]any{"model": "from-params"}

	for name, tc := range map[string]struct {
		params map[string]any
		route  string
		config map[string]string
		want   string
	}{
		"params":         {params, "from-route", config, "from-params"},
		"route":          {nil, "from-route", config, "from-route"},
		"config":         {nil, "", config, "from-config"},
		"recommendation": {nil, "", nil, "from-layer"},
	} {
		t.Run(name, func(t *testing.T) {
			req := Request{Node: "asset.key_art", Recipe: "image.key_art", Model: tc.route, Prompt: "a yeti", Params: tc.params}
			out, err := Build(req, Config{Models: tc.config}, (&recorder{}).upload, noSets, func(string) (string, error) { return "from-layer", nil })
			if err != nil {
				t.Fatal(err)
			}
			if got := bodyJSON(t, out)["base_model_id"]; got != tc.want {
				t.Errorf("model = %v, want %s", got, tc.want)
			}
		})
	}
}

func TestBuildAVideoFromAnUpstreamImage(t *testing.T) {
	rec := &recorder{}
	req := Request{
		Node: "asset.hero_clip", Recipe: "video.image_to_video",
		Params: map[string]any{"duration": "6s"},
		Inputs: []Input{{Node: "asset.key_art", Kind: "asset", Refs: []string{"sha256:art"}, Files: []File{{Ref: "sha256:art", Size: 5, MediaType: "image/png"}}}},
	}

	out, err := Build(req, Config{Models: map[string]string{"video": "kling-2"}}, rec.upload, noSets, noDefault)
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

	out, err := Build(req, Config{}, (&recorder{}).upload, noSets, func(m string) (string, error) { return "eleven-v3", nil })
	if err != nil {
		t.Fatal(err)
	}

	body := bodyJSON(t, out)
	if body["prompt"] != "Das Fest beginnt" || body["base_model_id"] != "eleven-v3" || body["modality"] != "audio" {
		t.Errorf("body = %v", body)
	}
}

// A trend from a feed guides the prompt; a date from one does not.
func TestBuildWithFeedValues(t *testing.T) {
	req := Request{
		Node: "asset.banner", Recipe: "image.banner", Prompt: "A festival banner", Params: map[string]any{"model": "flux"},
		Inputs: []Input{
			{Node: "feed.trends#8a1f", Kind: "feed", Data: json.RawMessage(`{"id":"8a1f","title":"Snow forts","summary":"Players build forts together."}`)},
			{Node: "feed.liveops.event", Kind: "feed", Data: json.RawMessage(`"Winter Festival"`), Text: "Winter Festival"},
			{Node: "feed.liveops.end_date", Kind: "feed", Data: json.RawMessage(`{"end":"2027-01-06"}`)},
		},
	}

	out, err := Build(req, Config{}, (&recorder{}).upload, noSets, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got := bodyJSON(t, out)["prompt"]; got != "A festival banner. Snow forts: Players build forts together. Winter Festival" {
		t.Errorf("prompt = %q", got)
	}
}

func TestBuildRejects(t *testing.T) {
	cases := map[string]struct {
		req  Request
		want string
	}{
		"unknown recipe":   {Request{Recipe: "text.poem"}, "image.*, video.*, audio.* and three_d.*"},
		"unknown param":    {Request{Recipe: "image.x", Params: map[string]any{"model": "m", "shade": "red"}}, `unknown field "shade"`},
		"bad duration":     {Request{Recipe: "video.x", Params: map[string]any{"model": "m", "duration": "long"}}, "must be seconds"},
		"undescribed file": {Request{Recipe: "image.x", Params: map[string]any{"model": "m"}, Inputs: []Input{{Node: "asset.a", Kind: "asset", Refs: []string{"sha256:x"}}}}, ""},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Build(tc.req, Config{}, (&recorder{}).upload, noSets, noDefault)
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

func TestEntityFor(t *testing.T) {
	e, ok := EntityFor(yeti)
	if !ok || e.Node != "entity.yeti" || e.Category != "character" || len(e.Files) != 1 {
		t.Fatalf("EntityFor = %+v, %v", e, ok)
	}
	// The name and description are what a model reads; the key is in neither.
	if e.SetName() != "yeti" || e.SetDescription() != yeti.Prompt || len(e.Key) != 12 {
		t.Errorf("name = %q, description = %q, key = %q", e.SetName(), e.SetDescription(), e.Key)
	}

	// The prompt is not part of the set, so it does not change the key.
	reworded := yeti
	reworded.Prompt = "a taller yeti"
	if r, _ := EntityFor(reworded); r.Key != e.Key {
		t.Errorf("a new prompt changed the key")
	}

	// New images do.
	redrawn := yeti
	redrawn.Views = map[string]string{"front": "sha256:front2"}
	redrawn.Files = []File{{Ref: "sha256:front2", Size: 10, MediaType: "image/png"}}
	if r, _ := EntityFor(redrawn); r.Key == e.Key {
		t.Errorf("new images kept the key")
	}

	// An entity with no images has no set.
	if _, ok := EntityFor(Input{Node: "entity.brand", Kind: "entity", EntityType: "brand"}); ok {
		t.Errorf("an entity without images has a set")
	}
}

func TestCategory(t *testing.T) {
	for entityType, want := range map[string]string{"character": "character", "prop": "object", "location": "scene", "vfx": "effect", "brand": "general", "": "general"} {
		if got := Category(entityType); got != want {
			t.Errorf("Category(%q) = %q, want %q", entityType, got, want)
		}
	}
}

func TestRecordedSetNeedsTheSameKey(t *testing.T) {
	id := uuid.New()
	e := Entity{Key: "abc"}

	if _, ok := e.RecordedSet(); ok {
		t.Error("an entity without a record has a set")
	}

	e.Resource = &Resource{Key: "abc", ID: id.String()}
	if got, ok := e.RecordedSet(); !ok || got != id {
		t.Errorf("RecordedSet = %v, %v", got, ok)
	}

	e.Resource = &Resource{Key: "old", ID: id.String()}
	if _, ok := e.RecordedSet(); ok {
		t.Error("a set made from other images was reused")
	}

	e.Resource = &Resource{Key: "abc", ID: "not-an-id"}
	if _, ok := e.RecordedSet(); ok {
		t.Error("a malformed ID was used")
	}
}
