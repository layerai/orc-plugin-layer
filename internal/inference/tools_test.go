package inference

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
)

// Schemas shaped like Layer's, cut to the fields the tests use.
const (
	inpaintSchema = `{"x-base-model-id": "flux-fill", "required": ["prompt"],
		"x-source": {"modality": "image", "required": true, "takes_mask": true},
		"properties": {
			"prompt": {"type": "string"},
			"seed": {"type": "integer"},
			"aspect_ratio": {"default": "SQUARE_2K", "enum": ["SQUARE_1K", "PORTRAIT_9_16_1K", "PORTRAIT_9_16_2K", "LANDSCAPE_16_9_1K"]},
			"guidance_file_reference_image": {"x-layer": {"nodeValueType": "image", "guidanceTypes": [{"maxCount": 2}]}}}}`
	upscaleSchema = `{"x-base-model-id": "crisp", "x-source": {"modality": "image", "required": true},
		"properties": {"upscale_factor": {"type": "string"}}}`
	swapSchema = `{"x-base-model-id": "swapper", "required": ["guidance_file_reference_image"],
		"x-source": {"modality": "video", "required": true},
		"properties": {"prompt": {"type": "string"},
			"guidance_file_reference_image": {"minItems": 1, "x-layer": {"nodeValueType": "image", "guidanceTypes": [{"maxCount": 4}]}}}}`
	lipsyncSchema = `{"x-base-model-id": "sync", "required": ["guidance_file_reference_audio"],
		"x-source": {"modality": "video", "required": true},
		"properties": {"guidance_file_reference_audio": {"minItems": 1, "x-layer": {"nodeValueType": "audio", "guidanceTypes": [{"maxCount": 1}]}}}}`
	videoSchema = `{"x-base-model-id": "kling", "required": ["prompt"],
		"properties": {"prompt": {"type": "array"}, "duration_seconds": {"type": "number"},
			"aspect_ratio": {"const": "PORTRAIT_9_16_1080p", "default": "PORTRAIT_9_16_1080p"},
			"guidance_file_last_frame": {"x-layer": {"nodeValueType": "image", "guidanceTypes": [{"maxCount": 1}]}},
			"guidance_file_reference_image": {"x-layer": {"nodeValueType": "image", "guidanceTypes": [{"maxCount": 3}]}},
			"guidance_file_first_frame": {"x-layer": {"nodeValueType": "image", "guidanceTypes": [{"maxCount": 1}]}}}}`
	speechSchema = `{"x-base-model-id": "eleven", "required": ["prompt"], "properties": {"prompt": {"type": "string"}}}`
	dubSchema    = `{"x-base-model-id": "dubber", "required": ["target_language"],
		"x-source": {"modality": "video", "required": true}, "properties": {"target_language": {"type": "string"}}}`
	rigSchema = `{"x-base-model-id": "rigger", "x-source": {"modality": "three_d", "required": true}, "properties": {}}`
)

func schemaOf(t *testing.T, text string) ReadToolSchema {
	t.Helper()

	return func(string, string) (ToolSchema, error) {
		var s ToolSchema
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			t.Fatal(err)
		}
		return s, nil
	}
}

// from is an input with one file, whose ref is its node's name.
func from(node, mediaType string) Input {
	kind, _, _ := strings.Cut(node, ".")
	return Input{Node: node, Kind: kind, Refs: []string{"sha256:" + node}, Files: []File{{Ref: "sha256:" + node, MediaType: mediaType}}}
}

// fileID is the ID recorder gives a file.
func fileID(ref string) string { return uuid.NewSHA1(uuid.Nil, []byte("sha256:"+ref)).String() }

func buildTool(t *testing.T, req Request, cfg Config, schema string) (map[string]any, *recorder, error) {
	t.Helper()

	tool, ok := ToolFor(req.Recipe)
	if !ok {
		t.Fatalf("%s is not a tool", req.Recipe)
	}
	rec := &recorder{}
	run, err := BuildTool(req, cfg, tool, rec.upload, (&setRecorder{}).set, schemaOf(t, schema))

	return bodyJSON(t, run.Body), rec, err
}

func fileIDs(t *testing.T, input any, field string) []string {
	t.Helper()

	var ids []string
	files, _ := input.(map[string]any)[field].([]any)
	for _, f := range files {
		ids = append(ids, f.(map[string]any)["file_id"].(string))
	}

	return ids
}

func TestToolFor(t *testing.T) {
	for recipe, want := range map[string]string{"image.upscale": "image.upscale", "3d.rig": "three_d.rig", "three_d.rig": "three_d.rig", "world.create": "world.create", "image.key_art": "", "video.image_to_video": ""} {
		got, ok := ToolFor(recipe)
		if ok != (want != "") || (ok && got != want) {
			t.Errorf("ToolFor(%s) = %q, %v", recipe, got, ok)
		}
	}
	for recipe, want := range map[string]string{"image.upscal": "image.upscale", "video.lip_sync": "video.lipsync", "image.colorizer": "image.colorize", "image.key_art": "", "image.banner": "", "image.text": "", "video.hook": "", "image.screenshot": ""} {
		if got := NearTool(recipe); got != want {
			t.Errorf("NearTool(%s) = %q, want %q", recipe, got, want)
		}
	}
}

// By default an edit works on the first image, and the rest are references.
func TestBuildToolPlacesFiles(t *testing.T) {
	req := Request{
		Node: "asset.x", Recipe: "image.inpaint", Prompt: "snow",
		Params: map[string]any{"aspect_ratio": "9:16", "seed": 7.0, "batch_size": 2.0},
		Inputs: []Input{from("asset.a", "image/png"), from("material.b", "image/jpeg")},
	}
	body, _, err := buildTool(t, req, Config{Session: "orc", BatchSize: 4}, inpaintSchema)
	if err != nil {
		t.Fatal(err)
	}

	in := body["input"].(map[string]any)
	if body["source_file_id"] != fileID("asset.a") || body["base_model_id"] != "flux-fill" || body["session_name"] != "orc" || body["batch_size"] != 2.0 {
		t.Errorf("body = %v", body)
	}
	if in["prompt"] != "snow" || in["seed"] != 7.0 || in["aspect_ratio"] != "PORTRAIT_9_16_2K" {
		t.Errorf("input = %v", in)
	}
	if got := fileIDs(t, in, "guidance_file_reference_image"); !slices.Equal(got, []string{fileID("material.b")}) {
		t.Errorf("references = %v", got)
	}
}

func TestBuildToolWithNamedFiles(t *testing.T) {
	req := Request{
		Node: "asset.x", Recipe: "image.inpaint", Prompt: "snow",
		Params: map[string]any{"source": "asset.art", "mask": "material.mask", "guidance_file_reference_image": []any{"asset.ref"}},
		Inputs: []Input{from("material.mask", "image/png"), from("asset.ref[de]", "image/png"), from("asset.art", "image/png")},
	}
	body, _, err := buildTool(t, req, Config{}, inpaintSchema)
	if err != nil {
		t.Fatal(err)
	}
	if body["source_file_id"] != fileID("asset.art") || body["mask_file_id"] != fileID("material.mask") {
		t.Errorf("body = %v", body)
	}
	if got := fileIDs(t, body["input"], "guidance_file_reference_image"); !slices.Equal(got, []string{fileID("asset.ref[de]")}) {
		t.Errorf("references = %v", got)
	}
}

// A clip starts from its first image; a last frame has to be named.
func TestBuildToolForVideo(t *testing.T) {
	req := Request{
		Node: "asset.x", Recipe: "video.create", Prompt: "the gate opens", Params: map[string]any{"duration": "6s", "aspect_ratio": "9:16"},
		Inputs: []Input{from("asset.a", "image/png"), from("asset.b", "image/png")},
	}
	body, _, err := buildTool(t, req, Config{BatchSize: 3}, videoSchema)
	if err != nil {
		t.Fatal(err)
	}

	in := body["input"].(map[string]any)
	if p, _ := in["prompt"].([]any); len(p) != 1 || p[0] != "the gate opens" {
		t.Errorf("prompt = %v", in["prompt"])
	}
	if in["duration_seconds"] != 6.0 || in["aspect_ratio"] != "PORTRAIT_9_16_1080p" || body["batch_size"] != 3.0 {
		t.Errorf("body = %v", body)
	}
	if got := fileIDs(t, in, "guidance_file_first_frame"); !slices.Equal(got, []string{fileID("asset.a")}) {
		t.Errorf("first frame = %v", got)
	}
	if in["guidance_file_last_frame"] != nil || len(fileIDs(t, in, "guidance_file_reference_image")) != 1 {
		t.Errorf("input = %v", in)
	}
}

// An entity is its reference set, except where the model requires an image.
func TestBuildToolWithAnEntity(t *testing.T) {
	hero := yeti
	hero.Node = "entity.hero"
	req := Request{Node: "asset.x", Recipe: "video.character_swap", Inputs: []Input{yeti, hero, from("asset.clip", "video/mp4")}}
	body, rec, err := buildTool(t, req, Config{}, swapSchema)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileIDs(t, body["input"], "guidance_file_reference_image"); len(got) != 1 || len(rec.uploaded) != 2 {
		t.Errorf("references = %v, uploads = %v", got, rec.uploaded)
	}
	if sets, _ := body["reference_sets"].([]any); len(sets) != 1 {
		t.Errorf("reference sets = %v, want only the hero's", sets)
	}
}

func TestBuildToolKeepsListedReferenceSets(t *testing.T) {
	voice := uuid.NewString()
	req := Request{
		Node: "asset.vo", Recipe: "audio.tts", Params: map[string]any{"reference_sets": []any{map[string]any{"set_id": voice}}},
		Inputs: []Input{yeti, {Node: "copy.line", Kind: "copy", Text: "The festival begins"}},
	}
	body, _, err := buildTool(t, req, Config{}, speechSchema)
	if err != nil {
		t.Fatal(err)
	}
	// The voice reads the copy, not what the yeti looks like.
	if got := body["input"].(map[string]any)["prompt"]; got != "The festival begins" {
		t.Errorf("prompt = %q", got)
	}
	if sets := body["reference_sets"].([]any); len(sets) != 2 || sets[0].(map[string]any)["set_id"] != voice {
		t.Errorf("reference sets = %v", sets)
	}
}

func TestBuildToolForOtherSources(t *testing.T) {
	dub := Request{Node: "asset.x[pt-BR]", Recipe: "video.dub", Axes: map[string]string{"locale": "pt-BR"}, Inputs: []Input{from("asset.clip", "video/mp4")}}
	body, _, err := buildTool(t, dub, Config{BatchSize: 4}, dubSchema)
	if err != nil || body["input"].(map[string]any)["target_language"] != "pt" {
		t.Errorf("dub = %v, %v", body, err)
	}
	if body["batch_size"] != nil {
		t.Errorf("an edit asked for %v outputs", body["batch_size"])
	}

	lipsync := Request{Node: "asset.x", Recipe: "video.lipsync", Inputs: []Input{from("asset.vo", "audio/mpeg"), from("asset.clip", "video/mp4")}}
	body, _, err = buildTool(t, lipsync, Config{}, lipsyncSchema)
	if err != nil || body["source_file_id"] != fileID("asset.clip") || len(fileIDs(t, body["input"], "guidance_file_reference_audio")) != 1 {
		t.Errorf("lipsync = %v, %v", body, err)
	}

	rig := Request{Node: "asset.x", Recipe: "3d.rig", Inputs: []Input{from("asset.mesh", "model/gltf-binary")}}
	if body, _, err = buildTool(t, rig, Config{}, rigSchema); err != nil || body["source_file_id"] != fileID("asset.mesh") {
		t.Errorf("rig = %v, %v", body, err)
	}
}

// What a tool cannot take is refused before anything is uploaded.
func TestBuildToolRejects(t *testing.T) {
	art, clip := from("asset.art", "image/png"), from("asset.clip", "video/mp4")
	many := art
	many.Refs = []string{"sha256:asset.art", "sha256:2"}
	many.Files = []File{{Ref: "sha256:asset.art", MediaType: "image/png"}, {Ref: "sha256:2", MediaType: "image/png"}}

	for name, tc := range map[string]struct {
		recipe, prompt, schema string
		params                 map[string]any
		inputs                 []Input
		want                   string
	}{
		"unknown field":       {"image.upscale", "", upscaleSchema, map[string]any{"width": 10.0}, []Input{art}, `takes no "width"; it takes upscale_factor, source`},
		"no source":           {"image.upscale", "", upscaleSchema, nil, nil, "image.upscale works on an image"},
		"a source's kind":     {"image.upscale", "", upscaleSchema, nil, []Input{clip}, "has no place for video/mp4"},
		"a second image":      {"image.upscale", "", upscaleSchema, nil, []Input{many}, "has no place for image/png"},
		"a prompt":            {"image.upscale", "sharper", upscaleSchema, nil, []Input{art}, "takes no prompt"},
		"no prompt":           {"image.inpaint", "", inpaintSchema, nil, []Input{art}, "needs prompt"},
		"no mask taken":       {"image.upscale", "", upscaleSchema, map[string]any{"mask": "asset.art"}, []Input{art}, "takes no mask"},
		"an input not listed": {"image.inpaint", "x", inpaintSchema, map[string]any{"mask": "material.m"}, []Input{art}, "add it to the asset's from or uses"},
		"a mask's kind":       {"image.inpaint", "x", inpaintSchema, map[string]any{"mask": "asset.clip"}, []Input{art, clip}, "asset.clip has none"},
		"a source to create":  {"video.create", "x", videoSchema, map[string]any{"source": "asset.art"}, []Input{art}, "takes no source"},
		"no audio":            {"video.lipsync", "", lipsyncSchema, nil, []Input{clip}, "needs guidance_file_reference_audio"},
		"too many":            {"video.create", "x", videoSchema, map[string]any{"guidance_file_last_frame": "asset.art"}, []Input{many}, "takes 1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, rec, err := buildTool(t, Request{Node: "asset.x", Recipe: tc.recipe, Prompt: tc.prompt, Params: tc.params, Inputs: tc.inputs}, Config{}, tc.schema)
			var inputErr *InputError
			if !errors.As(err, &inputErr) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want an InputError mentioning %q", err, tc.want)
			}
			if len(rec.uploaded) != 0 {
				t.Errorf("uploaded %v", rec.uploaded)
			}
		})
	}
}

func TestToolModel(t *testing.T) {
	cfg := Config{Models: map[string]string{"image": "flux", "image.upscale": "crisp"}}
	for name, tc := range map[string]struct {
		req  Request
		cfg  Config
		tool string
		want []string
	}{
		"the asset's":                {Request{Model: "routed", Params: map[string]any{"model": "own"}}, cfg, "image.upscale", []string{"own"}},
		"the route's":                {Request{Model: "routed"}, cfg, "image.upscale", []string{"routed"}},
		"the tool's config":          {Request{}, cfg, "image.upscale", []string{"crisp"}},
		"the modality's, not in use": {Request{}, cfg, "image.erase", []string{"flux", ""}},
		"the tool's default":         {Request{}, Config{}, "image.erase", []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			_, err := toolSchema(tc.req, tc.cfg, tc.tool, func(_, model string) (ToolSchema, error) {
				asked = append(asked, model)
				if model == "flux" {
					return ToolSchema{}, &layer.Error{Status: 400, ErrorCode: modelNotInPool}
				}
				return ToolSchema{}, nil
			})
			if err != nil || !slices.Equal(asked, tc.want) {
				t.Errorf("asked for %q, %v; want %q", asked, err, tc.want)
			}
		})
	}

	// A model the asset names is never swapped for another.
	_, err := toolSchema(Request{Params: map[string]any{"model": "own"}}, Config{}, "image.erase", func(string, string) (ToolSchema, error) {
		return ToolSchema{}, &layer.Error{Status: 400, ErrorCode: modelNotInPool}
	})
	if err == nil {
		t.Error("the asset's model was swapped")
	}
}

// TestToolKeysMatchLayer compares toolKeys with the tools Layer lists. It needs
// LAYER_API_KEY and LAYER_WORKSPACE_ID. Layer leaves out the tools the
// workspace may not run, so those only show in the log.
func TestToolKeysMatchLayer(t *testing.T) {
	key, workspace := os.Getenv("LAYER_API_KEY"), os.Getenv("LAYER_WORKSPACE_ID")
	if key == "" || workspace == "" {
		t.Skip("set LAYER_API_KEY and LAYER_WORKSPACE_ID to compare with Layer")
	}

	c, err := layer.New(layer.WithAPIKey(key))
	if err != nil {
		t.Fatal(err)
	}

	listed := map[string]bool{}
	params := &api.ListInferenceToolsParams{}
	for {
		resp, err := c.API.ListInferenceToolsWithResponse(context.Background(), uuid.MustParse(workspace), params)
		if err != nil {
			t.Fatal(err)
		}
		if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
			t.Fatal(err)
		}
		for _, tool := range resp.JSON200.InferenceTools {
			listed[tool.Key] = true
			if !slices.Contains(toolKeys, tool.Key) {
				t.Errorf("Layer's %s is not in toolKeys", tool.Key)
			}
		}
		next, err := resp.JSON200.Pagination.NextCursor.Get()
		if err != nil || next == "" {
			break
		}
		params.Cursor = &next
	}

	for _, tool := range toolKeys {
		if !listed[tool] {
			t.Logf("this workspace cannot run %s", tool)
		}
	}
}
