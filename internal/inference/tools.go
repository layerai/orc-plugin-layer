package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
)

// A recipe that names a Layer tool, such as image.upscale, runs that tool.
// What the tool takes depends on the model it runs on, so the request is built
// from the tool's schema on that model, read from Layer for each run.

// ---- Naming a tool ----

// ToolFor returns the Layer tool a recipe names. Layer's three_d.* tools are
// also 3d.*.
func ToolFor(recipe string) (string, bool) {
	key := toolKey(recipe)

	return key, slices.Contains(toolKeys, key)
}

// NearTool returns the tool a recipe that names none is probably a typo of,
// or "".
func NearTool(recipe string) string {
	key := toolKey(recipe)
	modality, name, _ := strings.Cut(key, ".")

	for _, tool := range toolKeys {
		toolModality, toolName, _ := strings.Cut(tool, ".")
		allowed := 2
		if len(toolName) <= 6 {
			allowed = 1
		}
		if d := editDistance(name, toolName); toolModality == modality && d > 0 && d <= allowed {
			return tool
		}
	}

	return ""
}

func toolKey(recipe string) string {
	if name, ok := strings.CutPrefix(recipe, "3d."); ok {
		return "three_d." + name
	}

	return recipe
}

func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}

	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			diagonal, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diagonal+cost)
		}
	}

	return row[len(b)]
}

// ---- The tool's schema ----

// ToolSchema is what a run of a tool takes on one model.
type ToolSchema struct {
	Properties map[string]toolField `json:"properties"`
	Required   []string             `json:"required"`
	Model      string               `json:"x-base-model-id"`

	// Source is what an edit works on; nil for a tool that makes something new.
	Source *struct {
		Modality  string `json:"modality"`
		Required  bool   `json:"required"`
		TakesMask bool   `json:"takes_mask"`
	} `json:"x-source"`
}

type toolField struct {
	Type     any   `json:"type"`
	Enum     []any `json:"enum"`
	Const    any   `json:"const"`
	Default  any   `json:"default"`
	MinItems int   `json:"minItems"`
	MaxItems int   `json:"maxItems"`

	Layer struct {
		ValueType     string `json:"nodeValueType"`
		GuidanceTypes []struct {
			MaxCount int `json:"maxCount"`
		} `json:"guidanceTypes"`
	} `json:"x-layer"`
}

// ReadToolSchema returns a tool's schema on a model, or on the tool's default
// model when the model is "".
type ReadToolSchema func(tool, model string) (ToolSchema, error)

// ToolRun is a run of a tool, ready to send.
type ToolRun struct {
	Tool string
	Body api.RunInferenceToolInput
}

// modelNotInPool is Layer's error for a model the tool does not run on.
const modelNotInPool = "INFERENCE_TOOL_MODEL_NOT_IN_POOL"

// toolSchema reads the tool's schema on the model the run takes: the asset's
// params.model, the route's model, config.models for the tool, config.models
// for its modality if the tool runs on that model, else the tool's default.
func toolSchema(req Request, cfg Config, tool string, read ReadToolSchema) (ToolSchema, error) {
	model, _ := req.Params["model"].(string)
	if model == "" {
		model = req.Model
	}
	if model == "" {
		model = cfg.Models[tool]
	}
	if model != "" {
		return read(tool, model)
	}

	modality, _, _ := strings.Cut(tool, ".")
	schema, err := read(tool, cfg.Models[modality])

	var apiErr *layer.Error
	if cfg.Models[modality] != "" && errors.As(err, &apiErr) && apiErr.ErrorCode == modelNotInPool {
		return read(tool, "")
	}

	return schema, err
}

// ---- Building a run ----

// runFields are the params that are the run's own fields, not the tool's.
var runFields = []string{"batch_size", "masked_edit_output", "reference_sets", "session_id", "source_transform"}

// BuildTool turns an ORC request into a run of a tool. Everything that can be
// checked against the schema is, before anything is uploaded.
func BuildTool(req Request, cfg Config, tool string, upload Uploader, sets ReferenceSets, read ReadToolSchema) (ToolRun, error) {
	schema, err := toolSchema(req, cfg, tool, read)
	if err != nil {
		return ToolRun{}, err
	}

	b := toolBuilder{req: req, tool: tool, schema: schema, body: map[string]any{}, input: map[string]any{}, slots: map[string][]File{}, used: map[string]bool{}}
	if err := b.params(); err != nil {
		return ToolRun{}, &InputError{err}
	}
	if err := b.files(); err != nil {
		return ToolRun{}, &InputError{err}
	}
	if err := b.prompt(); err != nil {
		return ToolRun{}, &InputError{err}
	}
	if err := b.checkRequired(); err != nil {
		return ToolRun{}, &InputError{err}
	}

	if schema.Model != "" {
		b.body["base_model_id"] = schema.Model
	}
	// An edit makes one output unless the asset asks for more.
	if _, ok := b.body["batch_size"]; !ok && schema.Source == nil && cfg.BatchSize > 1 {
		b.body["batch_size"] = cfg.BatchSize
	}
	if cfg.Session != "" {
		b.body["session_name"] = cfg.Session
	}

	if err := b.upload(upload); err != nil {
		return ToolRun{}, err
	}
	if err := b.referenceSets(sets); err != nil {
		return ToolRun{}, err
	}
	b.body["input"] = b.input

	// Through JSON, so a value of the wrong type is an error that names it.
	data, err := json.Marshal(b.body)
	if err != nil {
		return ToolRun{}, err
	}
	run := ToolRun{Tool: tool}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&run.Body); err != nil {
		return ToolRun{}, &InputError{fmt.Errorf("params: %w", err)}
	}

	return run, nil
}

type toolBuilder struct {
	req    Request
	tool   string
	schema ToolSchema

	body  map[string]any
	input map[string]any

	// The files the run takes, until they are uploaded.
	source, mask *File
	slots        map[string][]File

	// used are the inputs a param named, or whose images fill a file field, so
	// they are not used a second way.
	used map[string]bool
}

// params sorts the asset's params into the run's fields, the tool's fields and
// the inputs they name.
func (b *toolBuilder) params() error {
	for _, key := range slices.Sorted(maps.Keys(b.req.Params)) {
		value := b.req.Params[key]

		switch {
		case key == "model":
		case slices.Contains(runFields, key):
			b.body[key] = value

		case key == "source" || key == "mask":
			if err := b.namedFile(key, value); err != nil {
				return err
			}

		case key == "duration":
			seconds, err := durationSeconds(value)
			if err != nil {
				return err
			}
			if _, ok := b.schema.Properties["duration_seconds"]; !ok {
				return b.unknownParam(key)
			}
			b.input["duration_seconds"] = seconds

		default:
			field, ok := b.schema.Properties[key]
			if !ok {
				return b.unknownParam(key)
			}
			if names, ok := inputNames(value); ok && isFileField(key) {
				if err := b.namedFiles(key, field, names); err != nil {
					return err
				}
				continue
			}
			if key == "aspect_ratio" {
				value = aspectRatio(value, field)
			}
			b.input[key] = value
		}
	}

	// A dub's language is the locale it is made for.
	if _, ok := b.schema.Properties["target_language"]; ok && b.input["target_language"] == nil {
		if language, _, _ := strings.Cut(b.req.Axes["locale"], "-"); language != "" {
			b.input["target_language"] = language
		}
	}

	return nil
}

func (b *toolBuilder) unknownParam(key string) error {
	fields := slices.Sorted(maps.Keys(b.schema.Properties))
	if b.schema.Source != nil {
		fields = append(fields, "source")
		if b.schema.Source.TakesMask {
			fields = append(fields, "mask")
		}
	}

	return fmt.Errorf("%s on %s takes no %q; it takes %s", b.tool, b.schema.Model, key, strings.Join(fields, ", "))
}

// ---- Files ----

func isFileField(key string) bool { return strings.HasPrefix(key, "guidance_file_") }

// fieldKind is the kind of file a file field takes.
func (f toolField) kind() string {
	if f.Layer.ValueType == "mesh" {
		return "3d"
	}

	return f.Layer.ValueType
}

// capacity is how many files a file field takes.
func (f toolField) capacity() int {
	n := 0
	for _, t := range f.Layer.GuidanceTypes {
		n += t.MaxCount
	}
	if n == 0 {
		n = f.MaxItems
	}
	if n == 0 {
		return math.MaxInt
	}

	return n
}

// fileKind is what a file is to a tool: image, video, audio, or 3d for
// anything else, since meshes and worlds have no one media type.
func fileKind(mediaType string) string {
	switch kind, _, _ := strings.Cut(mediaType, "/"); kind {
	case "image", "video", "audio":
		return kind
	}

	return "3d"
}

func (b *toolBuilder) sourceKind() string {
	switch b.schema.Source.Modality {
	case "three_d", "world":
		return "3d"
	}

	return b.schema.Source.Modality
}

// inputNames reads a param that names inputs: asset.x, or a list of them.
func inputNames(value any) ([]string, bool) {
	switch v := value.(type) {
	case string:
		return []string{v}, true
	case []any:
		names := make([]string, 0, len(v))
		for _, item := range v {
			name, ok := item.(string)
			if !ok {
				return nil, false
			}
			names = append(names, name)
		}
		return names, len(names) > 0
	}

	return nil, false
}

// named returns the files of a kind of the inputs a param names. An asset made
// per axis is an input for each value the node depends on: asset.vo[de].
func (b *toolBuilder) named(key, name, kind string) ([]File, error) {
	var files []File
	found := false
	for _, in := range b.req.Inputs {
		base, _, _ := strings.Cut(in.Node, "[")
		if in.Node != name && base != name {
			continue
		}
		found = true
		b.used[in.Node] = true
		for _, f := range inputFiles(in) {
			if fileKind(f.MediaType) == kind {
				files = append(files, f)
			}
		}
	}

	switch {
	case !found:
		return nil, fmt.Errorf("%s names %q, which is not an input of %s: add it to the asset's from or uses", key, name, b.req.Node)
	case len(files) == 0:
		return nil, fmt.Errorf("%s takes %s, and %s has none", key, kindName(kind), name)
	}

	return files, nil
}

// namedFile sets the source or the mask to the one file of the input named.
func (b *toolBuilder) namedFile(key string, value any) error {
	name, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s must name an input of the asset, like asset.key_art", key)
	}
	if b.schema.Source == nil {
		return fmt.Errorf("%s makes something new and takes no %s", b.tool, key)
	}
	if key == "mask" && !b.schema.Source.TakesMask {
		return fmt.Errorf("%s on %s takes no mask", b.tool, b.schema.Model)
	}

	kind := "image"
	if key == "source" {
		kind = b.sourceKind()
	}
	files, err := b.named(key, name, kind)
	if err != nil {
		return err
	}
	if len(files) > 1 {
		return fmt.Errorf("%s takes one file, and %s has %d", key, name, len(files))
	}

	if key == "source" {
		b.source = &files[0]
	} else {
		b.mask = &files[0]
	}

	return nil
}

func (b *toolBuilder) namedFiles(key string, field toolField, names []string) error {
	for _, name := range names {
		files, err := b.named(key, name, field.kind())
		if err != nil {
			return err
		}
		b.slots[key] = append(b.slots[key], files...)
	}
	if n := len(b.slots[key]); n > field.capacity() {
		return fmt.Errorf("%s takes %d on %s, and the asset gives %d", key, field.capacity(), b.schema.Model, n)
	}

	return nil
}

// autoFields are the file fields filled from inputs no param names, in order:
// what a run starts from, then what guides it. The others, such as a last frame
// or a depth map, mean something an input alone does not say.
var autoFields = []string{
	"guidance_file_first_frame", "guidance_file_init_image", "guidance_file_init_video", "guidance_file_init_audio", "guidance_file_init_mesh",
	"guidance_file_reference_image", "guidance_file_reference_video", "guidance_file_reference_audio", "guidance_file_texture_image",
}

// files gives each file of the asset's from a place in the run: an edit's
// source is the first of its kind, and the rest fill the tool's file fields. A
// file with no place is an error, not a run paid for without it.
func (b *toolBuilder) files() error {
	for _, in := range b.req.Inputs {
		if (in.Kind != "asset" && in.Kind != "material") || b.used[in.Node] {
			continue
		}

		for _, f := range inputFiles(in) {
			kind := fileKind(f.MediaType)
			if b.schema.Source != nil && b.source == nil && kind == b.sourceKind() {
				b.source = &f
				continue
			}

			field := b.fieldFor(kind)
			if field == "" {
				return fmt.Errorf("%s on %s has no place for %s, a file of %s: %s", b.tool, b.schema.Model, f.MediaType, in.Node, b.takes())
			}
			b.slots[field] = append(b.slots[field], f)
		}
	}

	// An entity reaches a run as its reference set, but a field the model
	// requires is not satisfied by a set, so there its images are the files.
	for _, key := range b.schema.Required {
		field := b.schema.Properties[key]
		if !isFileField(key) || field.kind() != "image" {
			continue
		}
		for _, in := range b.req.Inputs {
			if in.Kind != "entity" || b.used[in.Node] || !b.missing(key) {
				continue
			}
			for _, f := range inputFiles(in) {
				if fileKind(f.MediaType) == "image" && len(b.slots[key]) < field.capacity() {
					b.slots[key] = append(b.slots[key], f)
					b.used[in.Node] = true
				}
			}
		}
	}

	if b.schema.Source != nil && b.schema.Source.Required && b.source == nil {
		return fmt.Errorf("%s works on %s, and %s has none: add it to the asset's from", b.tool, kindName(b.sourceKind()), b.req.Node)
	}
	if b.mask != nil && b.source == nil {
		return fmt.Errorf("a mask marks an area of the source, and %s has no source", b.req.Node)
	}

	return nil
}

// missing reports whether a file field the schema requires still lacks files.
func (b *toolBuilder) missing(key string) bool {
	return slices.Contains(b.schema.Required, key) && b.input[key] == nil &&
		len(b.slots[key]) < max(b.schema.Properties[key].MinItems, 1)
}

// fieldFor is the field the next file of a kind goes in: one the model
// requires, else the first with room.
func (b *toolBuilder) fieldFor(kind string) string {
	first := ""
	for _, key := range autoFields {
		field, ok := b.schema.Properties[key]
		if !ok || field.kind() != kind || b.input[key] != nil || len(b.slots[key]) >= field.capacity() {
			continue
		}
		if b.missing(key) {
			return key
		}
		if first == "" {
			first = key
		}
	}

	return first
}

// takes says which files the tool takes on the model.
func (b *toolBuilder) takes() string {
	var parts []string
	if b.schema.Source != nil {
		parts = append(parts, "one source ("+b.sourceKind()+")")
	}
	for _, key := range slices.Sorted(maps.Keys(b.schema.Properties)) {
		if !isFileField(key) {
			continue
		}
		limit := "any number"
		if n := b.schema.Properties[key].capacity(); n != math.MaxInt {
			limit = fmt.Sprintf("up to %d", n)
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", key, limit))
	}
	if len(parts) == 0 {
		return "it takes no files"
	}

	return "it takes " + strings.Join(parts, ", ")
}

func kindName(kind string) string {
	switch kind {
	case "image":
		return "an image"
	case "audio":
		return "an audio file"
	case "3d":
		return "a 3D file"
	}

	return "a " + kind
}

// inputFiles lists an input's files in a stable order: its refs, then an
// entity's views, the front first.
func inputFiles(in Input) []File {
	refs := append([]string(nil), in.Refs...)
	if front, ok := in.Views["front"]; ok {
		refs = append(refs, front)
	}
	for _, view := range slices.Sorted(maps.Keys(in.Views)) {
		if view != "front" {
			refs = append(refs, in.Views[view])
		}
	}

	var files []File
	for _, ref := range refs {
		if f, ok := fileFor(in, ref); ok {
			files = append(files, f)
		}
	}

	return files
}

// ---- Prompt and required fields ----

// speech is the tool whose prompt is spoken as it is.
const speech = "audio.tts"

func (b *toolBuilder) prompt() error {
	if _, ok := b.schema.Properties["prompt"]; !ok {
		// An entity's prompt describes it to a tool that reads one; the
		// asset's own is meant for the run.
		if b.req.Prompt != "" {
			return fmt.Errorf("%s on %s takes no prompt", b.tool, b.schema.Model)
		}
		return nil
	}

	text := prompt(b.req)
	if b.tool == speech {
		text = spoken(b.req)
	}
	switch {
	case text == "":
	case b.schema.Properties["prompt"].Type == "array":
		// A model that directs a clip shot by shot takes a list: one shot.
		b.input["prompt"] = []string{text}
	default:
		b.input["prompt"] = text
	}

	return nil
}

// spoken is what a voice says: the asset's prompt, else its copy. What an
// entity looks like and what a feed says about it are not lines to read.
func spoken(req Request) string {
	if req.Prompt != "" {
		return req.Prompt
	}

	var lines []string
	for _, in := range req.Inputs {
		if in.Kind == "copy" && in.Text != "" {
			lines = append(lines, in.Text)
		}
	}

	return strings.Join(lines, ". ")
}

func (b *toolBuilder) checkRequired() error {
	var missing []string
	for _, key := range b.schema.Required {
		if isFileField(key) {
			if b.missing(key) {
				missing = append(missing, key)
			}
		} else if b.input[key] == nil {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	return fmt.Errorf("%s on %s needs %s", b.tool, b.schema.Model, strings.Join(missing, ", "))
}

// ---- Aspect ratios ----

var (
	ratioPattern = regexp.MustCompile(`^\d+:\d+$`)
	layerRatio   = regexp.MustCompile(`^(SQUARE|(?:LANDSCAPE|PORTRAIT)_\d+_\d+)(?:_(.+))?$`)
)

// aspectRatio turns a ratio like 9:16 into the model's name for it, such as
// PORTRAIT_9_16_1K, at the resolution of the model's default. Any other value
// is left for Layer to read.
func aspectRatio(value any, field toolField) any {
	text, _ := value.(string)
	if !ratioPattern.MatchString(text) {
		return value
	}

	var w, h int
	_, _ = fmt.Sscanf(text, "%d:%d", &w, &h)
	name := fmt.Sprintf("PORTRAIT_%d_%d", w, h)
	switch {
	case w == h:
		name = "SQUARE"
	case w > h:
		name = fmt.Sprintf("LANDSCAPE_%d_%d", w, h)
	}

	resolution := ""
	if d := layerRatio.FindStringSubmatch(fmt.Sprint(field.Default)); d != nil {
		resolution = d[2]
	}

	found := ""
	options := field.Enum
	if field.Const != nil {
		options = []any{field.Const}
	}
	for _, option := range options {
		o := layerRatio.FindStringSubmatch(fmt.Sprint(option))
		if o == nil || o[1] != name {
			continue
		}
		if o[2] == resolution {
			return o[0]
		}
		if found == "" {
			found = o[0]
		}
	}
	if found == "" {
		return value
	}

	return found
}

// ---- Uploads and reference sets ----

func (b *toolBuilder) upload(upload Uploader) error {
	uploaded := map[string]uuid.UUID{}
	id := func(f File) (uuid.UUID, error) {
		if id, ok := uploaded[f.Ref]; ok {
			return id, nil
		}
		id, err := upload(f)
		if err != nil {
			return uuid.Nil, fmt.Errorf("uploading %s: %w", f.Ref, err)
		}
		uploaded[f.Ref] = id

		return id, nil
	}

	for key, f := range map[string]*File{"source_file_id": b.source, "mask_file_id": b.mask} {
		if f == nil {
			continue
		}
		fileID, err := id(*f)
		if err != nil {
			return err
		}
		b.body[key] = fileID
	}

	for _, key := range slices.Sorted(maps.Keys(b.slots)) {
		var files []map[string]any
		for _, f := range b.slots[key] {
			fileID, err := id(f)
			if err != nil {
				return err
			}
			files = append(files, map[string]any{"file_id": fileID})
		}
		b.input[key] = files
	}

	return nil
}

// referenceSets adds the sets of the entities the asset uses to those it lists
// itself, such as a voice.
func (b *toolBuilder) referenceSets(sets ReferenceSets) error {
	req := b.req
	req.Inputs = slices.DeleteFunc(slices.Clone(req.Inputs), func(in Input) bool { return b.used[in.Node] })
	made, err := referenceSets(req, sets)
	if err != nil || len(made) == 0 {
		return err
	}

	all := make([]any, 0, len(made))
	switch listed := b.body["reference_sets"].(type) {
	case nil:
	case []any:
		all = append(all, listed...)
	default:
		return &InputError{errors.New("params.reference_sets must be a list, like [{set_id: ...}]")}
	}
	for _, set := range made {
		all = append(all, set)
	}
	b.body["reference_sets"] = all

	return nil
}
