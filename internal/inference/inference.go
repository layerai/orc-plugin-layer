// Package inference turns an ORC generator request into a Layer inference
// request, and Layer's errors into the plugin protocol's. It is plain Go, so
// it builds and tests natively; the WebAssembly glue lives in package main.
package inference

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/layerai/layer-go/api"
)

// ---- ORC's request, as JSON ----

// Request is the generator request orc sends, by its JSON fields.
type Request struct {
	Node   string            `json:"node"`
	Recipe string            `json:"recipe"`
	Model  string            `json:"model,omitempty"`
	Prompt string            `json:"prompt,omitempty"`
	Params map[string]any    `json:"params,omitempty"`
	Axes   map[string]string `json:"axes,omitempty"`
	Inputs []Input           `json:"inputs,omitempty"`
}

// Input is one input of a request.
type Input struct {
	Node       string            `json:"node"`
	Kind       string            `json:"kind"`
	Refs       []string          `json:"refs,omitempty"`
	Views      map[string]string `json:"views,omitempty"`
	Files      []File            `json:"files,omitempty"`
	EntityType string            `json:"entity_type,omitempty"`
	Prompt     string            `json:"prompt,omitempty"`
	Text       string            `json:"text,omitempty"`

	// Data is the value a feed input selects, as JSON: a date, a fact, or
	// an item such as a Layer trend.
	Data json.RawMessage `json:"data,omitempty"`

	// Resource is what the plugin made of this input before, as orc
	// recorded it: an entity's reference set.
	Resource *Resource `json:"resource,omitempty"`
}

// Resource is something the plugin made in Layer for an ORC thing, which
// orc keeps and passes back: its ID, and Key, the version of the thing it
// was made from.
type Resource struct {
	Key string `json:"key,omitempty"`
	ID  string `json:"id"`
}

// File is a stored file orc describes.
type File struct {
	Ref       string `json:"ref"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`

	// ID is the Layer file orc recorded for the ref, when there is one.
	ID string `json:"id,omitempty"`
}

// ---- Config ----

// Config is the plugin's config block in project.yaml.
type Config struct {
	Workspace uuid.UUID
	BaseURL   string

	// Models sets the base model per modality (image, video, audio, three_d)
	// or per tool (image.upscale) when an asset does not name one with
	// params.model.
	Models map[string]string

	// BatchSize is how many outputs each asset asks for; orc keeps them all.
	BatchSize int

	// Session groups the runs in the Layer app.
	Session string

	// MaxCreativeUnits is the most one run may cost, by Layer's estimate.
	MaxCreativeUnits float64

	// Project is the Layer project that keeps stored outputs and whose
	// scoring rules judge tests, when the config names one.
	Project *uuid.UUID
}

// DefaultMaxCreativeUnits is the most one run may cost unless
// config.max_creative_units says otherwise: enough for an image or a short
// clip on most models, not for the most expensive video models.
const DefaultMaxCreativeUnits = 25.0

// CheckPrice refuses a run whose estimated price is above the limit. Nothing
// has been charged yet, so the user can raise the limit or pick another model.
func CheckPrice(model string, estimate, limit float64) error {
	if estimate <= limit {
		return nil
	}

	return &InputError{Err: fmt.Errorf(
		"%s is estimated at %.2f CU for this run, above config.max_creative_units (%g): raise the limit, or set a cheaper model on the asset (model: ...)",
		model, estimate, limit,
	)}
}

// ---- Building a request ----

// InputError is a request the plugin cannot turn into a Layer inference.
type InputError struct {
	Err error
}

func (e *InputError) Error() string { return e.Err.Error() }

func (e *InputError) Unwrap() error { return e.Err }

// Uploader uploads a stored file to Layer and returns its file ID.
type Uploader func(File) (uuid.UUID, error)

// DefaultModel returns Layer's recommended base model for a modality.
type DefaultModel func(modality string) (string, error)

// Modality maps a recipe to Layer's modality: image.*, video.*, audio.*, and
// three_d.* or 3d.*. Worlds and shaders are only made by tools.
func Modality(recipe string) (string, error) {
	prefix, _, _ := strings.Cut(recipe, ".")

	switch prefix {
	case "image", "video", "audio":
		return prefix, nil
	case "3d", "three_d":
		return "three_d", nil
	case "world", "shader":
		if _, ok := ToolFor(recipe); ok {
			return prefix, nil
		}
	}

	return "", fmt.Errorf("recipe %q: the Layer plugin handles image.*, video.*, audio.* and three_d.* recipes, world.create and shader.create", recipe)
}

// Build turns an ORC request into a Layer inference request. An entity's
// images become its reference set, from sets; upstream outputs are uploaded
// with upload; a missing model is filled in with defaultModel.
func Build(req Request, cfg Config, upload Uploader, sets ReferenceSets, defaultModel DefaultModel) (api.ExecuteInferenceV2Request, error) {
	var out api.ExecuteInferenceV2Request

	modality, err := Modality(req.Recipe)
	if err != nil {
		return out, &InputError{err}
	}

	// Params first: every other field below is set by the plugin.
	body := map[string]any{}
	model := ""
	for key, value := range req.Params {
		switch key {
		case "model":
			model, _ = value.(string)
		case "duration":
			seconds, err := durationSeconds(value)
			if err != nil {
				return out, &InputError{err}
			}
			body["duration_seconds"] = seconds
		default:
			body[key] = value
		}
	}

	if model == "" {
		model = req.Model
	}
	if model == "" {
		model = cfg.Models[modality]
	}
	if model == "" {
		if model, err = defaultModel(modality); err != nil {
			return out, err
		}
	}

	body["base_model_id"] = model
	body["modality"] = modality
	body["prompt"] = prompt(req)
	if _, ok := body["batch_size"]; !ok {
		body["batch_size"] = max(cfg.BatchSize, 1)
	}
	if cfg.Session != "" {
		body["session_name"] = cfg.Session
	}

	guidance, err := guidanceFiles(req, modality, upload)
	if err != nil {
		return out, err
	}
	if len(guidance) > 0 {
		body["guidance_files"] = guidance
	}

	refSets, err := referenceSets(req, sets)
	if err != nil {
		return out, err
	}
	if len(refSets) > 0 {
		body["reference_sets"] = refSets
	}

	// Through JSON, so an unknown param is an error that names it rather
	// than a field silently dropped.
	data, err := json.Marshal(body)
	if err != nil {
		return out, err
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, &InputError{fmt.Errorf("params: %w", err)}
	}

	return out, nil
}

// prompt combines the asset's prompt with the prompts of the entities it
// uses. An asset with no prompt of its own, such as text to speech, speaks
// its copy.
func prompt(req Request) string {
	parts := []string{}
	if req.Prompt != "" {
		parts = append(parts, req.Prompt)
	}

	for _, in := range req.Inputs {
		if in.Kind == "entity" && in.Prompt != "" && in.EntityType != "brand" {
			parts = append(parts, in.Prompt)
		}
	}

	if len(parts) == 0 {
		for _, in := range req.Inputs {
			if in.Kind == "copy" && in.Text != "" {
				parts = append(parts, in.Text)
			}
		}
	}

	for _, in := range req.Inputs {
		if in.Kind == "feed" {
			if context := feedContext(in); context != "" {
				parts = append(parts, context)
			}
		}
	}

	return strings.Join(parts, ". ")
}

// feedContext is what a feed value adds to the prompt: a string as it is,
// or an item's title and summary, such as a Layer trend's. Other values,
// like numbers and dates, are for the project's own logic, not the prompt.
func feedContext(in Input) string {
	if in.Text != "" {
		return in.Text
	}

	var item struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	}
	if json.Unmarshal(in.Data, &item) != nil || item.Title == "" {
		return ""
	}
	if item.Summary == "" {
		return item.Title
	}

	return item.Title + ": " + strings.TrimRight(item.Summary, ". ")
}

// referenceSets lists the reference sets of the entities a request uses.
func referenceSets(req Request, sets ReferenceSets) ([]map[string]any, error) {
	var out []map[string]any

	for _, in := range req.Inputs {
		if in.Kind != "entity" {
			continue
		}

		entity, ok := EntityFor(in)
		if !ok {
			continue
		}

		id, err := sets(entity)
		if err != nil {
			return nil, fmt.Errorf("reference set for %s: %w", in.Node, err)
		}
		out = append(out, map[string]any{"set_id": id})
	}

	return out, nil
}

// guidanceFiles uploads the upstream outputs a request is built from and says
// how Layer should use each: as the starting point.
func guidanceFiles(req Request, modality string, upload Uploader) ([]map[string]any, error) {
	var guidance []map[string]any
	uploaded := map[string]uuid.UUID{}

	add := func(in Input, ref, kind string) error {
		f, ok := fileFor(in, ref)
		if !ok {
			return fmt.Errorf("input %s: orc did not describe %s", in.Node, ref)
		}

		id, done := uploaded[ref]
		if !done {
			var err error
			if id, err = upload(f); err != nil {
				return fmt.Errorf("uploading %s from %s: %w", ref, in.Node, err)
			}
			uploaded[ref] = id
		}

		guidance = append(guidance, map[string]any{"file_id": id, "type": kind})

		return nil
	}

	for _, in := range req.Inputs {
		if in.Kind != "asset" {
			continue
		}

		for _, ref := range in.Refs {
			f, ok := fileFor(in, ref)
			if !ok {
				continue
			}
			if kind := startingPoint(modality, f.MediaType); kind != "" {
				if err := add(in, ref, kind); err != nil {
					return nil, err
				}
			}
		}
	}

	return guidance, nil
}

// startingPoint is how an upstream output guides a new one, or "" when it
// does not apply.
func startingPoint(modality, mediaType string) string {
	switch {
	case strings.HasPrefix(mediaType, "image/") && modality == "video":
		return "first_frame"
	case strings.HasPrefix(mediaType, "image/") && (modality == "image" || modality == "three_d"):
		return "init_image"
	case strings.HasPrefix(mediaType, "video/") && modality == "video":
		return "init_video"
	case strings.HasPrefix(mediaType, "audio/") && modality == "audio":
		return "init_audio"
	}

	return ""
}

func entityRefs(in Input) []string {
	refs := append([]string(nil), in.Refs...)
	for _, ref := range in.Views {
		refs = append(refs, ref)
	}

	return refs
}

func fileFor(in Input, ref string) (File, bool) {
	for _, f := range in.Files {
		if f.Ref == ref {
			return f, true
		}
	}

	return File{}, false
}

// durationSeconds reads a duration written as 6, 6.5, "6" or "6s".
func durationSeconds(value any) (float64, error) {
	switch v := value.(type) {
	case float64:
		return v, nil
	case int:
		return float64(v), nil
	case string:
		seconds, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v), "s"), 64)
		if err != nil {
			return 0, fmt.Errorf("params.duration %q must be seconds, like 6 or 6s", v)
		}
		return seconds, nil
	}

	return 0, fmt.Errorf("params.duration must be seconds, like 6 or 6s")
}
