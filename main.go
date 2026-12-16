//go:build wasip1

// Command orc-plugin-layer is the ORC plugin for Layer. It builds assets with
// Layer's REST API through the Layer Go SDK, sending every request through orc,
// which enforces the hosts and adds the API key the user approved.
//
//	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/storage"
)

// Version is this plugin's version.
const Version = "0.1.1" // x-release-please-version

// hosts are the hosts the plugin calls: Layer's API and media hosts, and
// Google Cloud Storage for uploads. testHosts adds a local server for tests.
var hosts = append([]string{"*.layer.ai", "storage.googleapis.com"}, testHosts...)

func init() {
	sdk.Register(sdk.Plugin{
		Description: sdk.Description{
			Name:     "layer",
			Version:  Version,
			Types:    []string{"provider", "judge", "backend"},
			Provider: &sdk.ProviderInfo{Recipes: []string{"image.*", "video.*", "audio.*", "3d.*"}},
			Permissions: sdk.Permissions{
				Hosts: hosts,
				Credentials: []sdk.Credential{{
					Name:        "layer",
					Description: "A Layer Personal Access Token (pat_...), from Settings, Personal Access Tokens in the Layer app",
				}},
			},
			Config: configSchema,
		},
		Provider: provider{},
		Judge:    judge{},
		Backend:  backend{},
	})
}

func main() {}

var configSchema = map[string]any{
	"type":     "object",
	"required": []string{"workspace"},
	"properties": map[string]any{
		"workspace":  map[string]any{"type": "string", "description": "The Layer workspace ID that runs and pays for generations"},
		"base_url":   map[string]any{"type": "string", "description": "Another Layer stack's API, instead of " + layer.DefaultBaseURL},
		"models":     map[string]any{"type": "object", "description": "Base model per modality (image, video, audio, three_d), when an asset does not set params.model"},
		"batch_size": map[string]any{"type": "integer", "description": "Outputs per asset, 1 by default"},
		"session":    map[string]any{"type": "string", "description": "Session the runs appear under in the Layer app, orc by default"},
		"rules":      map[string]any{"type": "object", "description": "Scoring rule ID or name per test (test.brand), for tests whose rule is not named like the test"},
		"project":    map[string]any{"type": "string", "description": "A Layer project ID: the project that keeps the outputs when the project's backend is this plugin, and whose scoring rules judge tests as well as the workspace's"},
		"min_score":  map[string]any{"type": "integer", "description": "The score from 0 to 100 a case must reach when its rule sets no threshold"},
		"max_creative_units": map[string]any{
			"type":        "number",
			"description": fmt.Sprintf("The most one run may cost in Creative Units, by Layer's estimate; %g by default", inference.DefaultMaxCreativeUnits),
		},
	},
}

// ---- Config and client ----

func config() (inference.Config, error) {
	cfg := inference.Config{BaseURL: layer.DefaultBaseURL, BatchSize: 1, Session: "orc", MaxCreativeUnits: inference.DefaultMaxCreativeUnits}

	raw, _ := sdk.Config("workspace")
	workspace, err := uuid.Parse(raw)
	if err != nil {
		return cfg, sdk.Errorf(sdk.CodeInvalidInput, "config.workspace must be a Layer workspace ID, got %q", raw)
	}
	cfg.Workspace = workspace

	if v, ok := sdk.Config("base_url"); ok && v != "" {
		cfg.BaseURL = v
	}
	if v, ok := sdk.Config("models"); ok && v != "" {
		if err := json.Unmarshal([]byte(v), &cfg.Models); err != nil {
			return cfg, sdk.Errorf(sdk.CodeInvalidInput, "config.models must map modalities to model IDs: %v", err)
		}
	}
	if v, ok := sdk.Config("batch_size"); ok && v != "" {
		if cfg.BatchSize, err = strconv.Atoi(v); err != nil || cfg.BatchSize < 1 {
			return cfg, sdk.Errorf(sdk.CodeInvalidInput, "config.batch_size must be a positive integer, got %q", v)
		}
	}
	if v, ok := sdk.Config("session"); ok && v != "" {
		cfg.Session = v
	}
	if v, ok := sdk.Config("project"); ok && v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return cfg, sdk.Errorf(sdk.CodeInvalidInput, "config.project must be a Layer project ID, got %q", v)
		}
		cfg.Project = &id
	}
	if v, ok := sdk.Config("max_creative_units"); ok && v != "" {
		if cfg.MaxCreativeUnits, err = strconv.ParseFloat(v, 64); err != nil || cfg.MaxCreativeUnits <= 0 {
			return cfg, sdk.Errorf(sdk.CodeInvalidInput, "config.max_creative_units must be a positive number, got %q", v)
		}
	}

	return cfg, nil
}

func client(cfg inference.Config) (*layer.Client, error) {
	base, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "config.base_url: %v", err)
	}

	return layer.New(
		layer.WithBaseURL(cfg.BaseURL),
		layer.WithoutAPIKey(),
		layer.WithHTTPClient(orcTransport{apiHost: base.Host}),
		layer.WithUserAgent("orc-plugin-layer/"+Version),
	)
}

// ---- Provider ----

type provider struct{}

func (provider) Submit(req sdk.Request) (*sdk.Submission, error) {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	// The SDK's request and the plugin's are the same JSON.
	var in inference.Request
	if err := remarshal(req, &in); err != nil {
		return nil, sdk.Errorf(sdk.CodeInternal, "reading the request: %v", err)
	}

	upload := uploader(ctx, c, cfg)
	body, err := inference.Build(in, cfg, upload, referenceSets(ctx, c, cfg, upload), defaultModel(ctx, c, cfg))
	if err != nil {
		return nil, protocolError(err)
	}

	price, err := estimate(ctx, c, cfg, body)
	if err != nil {
		return nil, protocolError(err)
	}

	run, err := c.RunInference(ctx, cfg.Workspace, body, layer.WithIdempotencyKey(idempotencyKey(req.Node, body)))
	if err != nil {
		return nil, protocolError(err)
	}

	sdk.Log("info", fmt.Sprintf("%s: started inference %s on %s, estimated at %.2f CU", req.Node, run.InferenceId, run.BaseModelId, price))

	return &sdk.Submission{Job: run.InferenceId.String()}, nil
}

func (provider) Poll(job string) (*sdk.Status, error) {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	id, err := uuid.Parse(job)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeNotFound, "job %q is not a Layer inference ID", job)
	}

	run, err := c.GetInference(ctx, cfg.Workspace, id)
	if err != nil {
		return nil, protocolError(err)
	}

	done, err := layer.Done(run)
	if err != nil {
		return nil, protocolError(err)
	}
	if !done {
		pollAfter := 2000
		if seconds, err := run.PollIntervalSeconds.Get(); err == nil && seconds > 0 {
			pollAfter = seconds * 1000
		}
		return sdk.Running(0, pollAfter), nil
	}

	if warning, err := run.ReferenceSetsWarning.Get(); err == nil && warning != "" {
		sdk.Log("warn", fmt.Sprintf("inference %s: %s", job, warning))
	}

	assets, _ := run.Outputs.Get()
	outputs := make([]sdk.Output, 0, len(assets))
	for _, a := range assets {
		outputs = append(outputs, sdk.Output{URL: a.Url, MediaType: a.ContentType})
	}

	return sdk.Done(outputs...), nil
}

func (provider) Cancel(job string) error {
	cfg, err := config()
	if err != nil {
		return err
	}
	c, err := client(cfg)
	if err != nil {
		return err
	}

	id, err := uuid.Parse(job)
	if err != nil {
		return nil
	}

	if err := c.CancelInference(context.Background(), cfg.Workspace, id); err != nil {
		return protocolError(err)
	}

	return nil
}

// ---- Helpers ----

// uploader gives Layer a stored file and returns its file ID. A file Layer
// already holds with the same hash and type, such as an output this plugin's
// backend stored, is used as it is. Otherwise the SDK starts an upload that
// names the hash, and orc streams the content from its store, so it never
// passes through the plugin.
func uploader(ctx context.Context, c *layer.Client, cfg inference.Config) inference.Uploader {
	return func(f inference.File) (uuid.UUID, error) {
		sum, err := storage.Hash(f.Ref)
		if err != nil {
			return uuid.Nil, err
		}

		found, err := lookup(ctx, c, cfg.Workspace, cfg.Project, []string{sum})
		if err != nil {
			return uuid.Nil, err
		}
		// A file stored under another type may be one Layer kept as uploaded,
		// which is no generation input.
		for _, held := range found {
			if held.ContentType == f.MediaType {
				return held.FileId, nil
			}
		}

		opts := []layer.UploadOption{layer.WithSHA256(sum)}
		if cfg.Project != nil {
			opts = append(opts, layer.WithProject(*cfg.Project))
		}

		upload, err := c.StartUpload(ctx, cfg.Workspace, "", f.MediaType, f.Size, opts...)
		if err != nil {
			return uuid.Nil, err
		}

		resp, err := sdk.HTTP(sdk.HTTPRequest{
			Method:  "PUT",
			URL:     upload.SessionURL,
			Headers: map[string]string{"Content-Type": f.MediaType},
			BodyRef: f.Ref,
		})
		if err != nil {
			return uuid.Nil, err
		}
		if resp.Status != 200 && resp.Status != 201 {
			return uuid.Nil, fmt.Errorf("storage returned %d for the upload of %s", resp.Status, f.Ref)
		}

		return upload.FileID, nil
	}
}

// estimate asks Layer what the run will cost and refuses it above
// config.max_creative_units. The estimate takes the same fields as the run.
func estimate(ctx context.Context, c *layer.Client, cfg inference.Config, body api.ExecuteInferenceV2Request) (float64, error) {
	var req api.EstimateInferencePriceV2JSONRequestBody
	if err := remarshal(body, &req); err != nil {
		return 0, sdk.Errorf(sdk.CodeInternal, "building the price estimate: %v", err)
	}

	resp, err := c.API.EstimateInferencePriceV2WithResponse(ctx, cfg.Workspace, &api.EstimateInferencePriceV2Params{}, req)
	if err != nil {
		return 0, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return 0, err
	}

	price := resp.JSON200.EstimatedPriceCreativeUnits
	model, _ := body.BaseModelId.Get()

	return price, inference.CheckPrice(model, price, cfg.MaxCreativeUnits)
}

// knownSets caches the reference set of each entity key for the life of the
// plugin instance, so a build looks each one up once.
var knownSets = map[string]uuid.UUID{}

// referenceSets finds an entity's reference set by its key, an external ref in
// the orc namespace, or uploads the entity's images and creates it.
func referenceSets(ctx context.Context, c *layer.Client, cfg inference.Config, upload inference.Uploader) inference.ReferenceSets {
	return func(e inference.Entity) (uuid.UUID, error) {
		if id, ok := knownSets[e.Key]; ok {
			return id, nil
		}

		id, found, err := findReferenceSet(ctx, c, cfg, e)
		if err != nil {
			return uuid.Nil, err
		}
		if !found {
			if id, err = createReferenceSet(ctx, c, cfg, e, upload); err != nil {
				return uuid.Nil, err
			}
			sdk.Log("info", fmt.Sprintf("%s: created reference set %q (%s)", e.Node, e.SetName(), id))
		}

		knownSets[e.Key] = id

		return id, nil
	}
}

func findReferenceSet(ctx context.Context, c *layer.Client, cfg inference.Config, e inference.Entity) (uuid.UUID, bool, error) {
	namespace := api.ExternalRefNamespace(inference.RefNamespace)
	resp, err := c.API.ListReferenceSetsWithResponse(ctx, cfg.Workspace, &api.ListReferenceSetsParams{
		ExternalNamespace: &namespace,
		ExternalKey:       &e.Key,
	})
	if err != nil {
		return uuid.Nil, false, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return uuid.Nil, false, err
	}

	sets := resp.JSON200.ReferenceSets
	if len(sets) == 0 {
		return uuid.Nil, false, nil
	}
	if sets[0].Status == api.ReferenceSetSummaryStatusArchived {
		return uuid.Nil, false, &inference.InputError{Err: fmt.Errorf(
			"the reference set for %s (%s) is archived in Layer: restore it, or change the entity's images to make a new one",
			e.Node, sets[0].ReferenceSetId,
		)}
	}

	return sets[0].ReferenceSetId, true, nil
}

// createReferenceSet uploads the entity's images and makes its set, holding
// the entity's key. When another build made the set first, Layer refuses the
// key and names that set, and the plugin uses it.
func createReferenceSet(ctx context.Context, c *layer.Client, cfg inference.Config, e inference.Entity, upload inference.Uploader) (uuid.UUID, error) {
	fileIDs := make([]uuid.UUID, 0, len(e.Files))
	for _, f := range e.Files {
		id, err := upload(f)
		if err != nil {
			return uuid.Nil, fmt.Errorf("uploading %s: %w", f.Ref, err)
		}
		fileIDs = append(fileIDs, id)
	}

	refs := []api.ExternalRefBody{{Namespace: api.ExternalRefNamespace(inference.RefNamespace), Key: e.Key}}
	body := api.CreateReferenceSetV2JSONRequestBody{
		Name:         e.SetName(),
		Category:     api.CreateReferenceSetRequestCategory(e.Category),
		FileIds:      &fileIDs,
		ExternalRefs: &refs,
	}
	if description := e.SetDescription(); description != "" {
		body.Description = nullable.NewNullableWithValue(description)
	}

	resp, err := c.API.CreateReferenceSetV2WithResponse(ctx, cfg.Workspace, &api.CreateReferenceSetV2Params{}, body)
	if err != nil {
		return uuid.Nil, err
	}

	err = layer.CheckResponse(resp.HTTPResponse, resp.Body)
	var conflict *layer.Error
	if errors.As(err, &conflict) && conflict.ErrorCode == "EXTERNAL_REF_TAKEN" {
		return uuid.Parse(conflict.ExistingID)
	}
	if err != nil {
		return uuid.Nil, err
	}

	return resp.JSON201.ReferenceSetId, nil
}

// defaultModel asks Layer for its recommended model for a modality.
func defaultModel(ctx context.Context, c *layer.Client, cfg inference.Config) inference.DefaultModel {
	return func(modality string) (string, error) {
		resp, err := c.API.GetBaseModelDefaultsWithResponse(ctx, cfg.Workspace, &api.GetBaseModelDefaultsParams{})
		if err != nil {
			return "", err
		}
		if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
			return "", err
		}

		models := resp.JSON200.FeaturedByModality[modality]
		if len(models) == 0 {
			return "", &inference.InputError{Err: fmt.Errorf("no recommended %s model for this workspace: set params.model or config.models.%s", modality, modality)}
		}

		return models[0], nil
	}
}

// idempotencyKey names one inference request, so a retried submit returns
// the first run instead of paying for another.
func idempotencyKey(node string, body api.ExecuteInferenceV2Request) string {
	data, _ := json.Marshal(body)
	sum := sha256.Sum256(append([]byte(node+"\n"), data...))

	return "orc-" + hex.EncodeToString(sum[:16])
}

func protocolError(err error) error {
	var sdkErr *sdk.Error
	if errors.As(err, &sdkErr) {
		return sdkErr
	}

	c := inference.Classify(err)

	return &sdk.Error{Code: c.Code, Message: c.Message, Retryable: c.Retryable, RetryAfterMS: c.RetryAfterMS}
}

func remarshal(from, to any) error {
	data, err := json.Marshal(from)
	if err != nil {
		return err
	}

	return json.Unmarshal(data, to)
}
