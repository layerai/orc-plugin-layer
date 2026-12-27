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
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/links"
	"github.com/layerai/orc-plugin-layer/internal/metrics"
	"github.com/layerai/orc-plugin-layer/internal/publishing"
	"github.com/layerai/orc-plugin-layer/internal/review"
	"github.com/layerai/orc-plugin-layer/internal/storage"
	"github.com/layerai/orc-plugin-layer/internal/trends"
)

// Version is this plugin's version.
const Version = "0.4.0" // x-release-please-version

// hosts are the hosts the plugin calls: Layer's API and media hosts, and
// Google Cloud Storage for uploads. testHosts adds a local server for tests.
var hosts = append([]string{"*.layer.ai", "storage.googleapis.com"}, testHosts...)

func init() {
	sdk.Register(sdk.Plugin{
		Description: sdk.Description{
			Name:      "layer",
			Version:   Version,
			Types:     []string{"generator", "judge", "storage", "feed", "publisher", "metrics"},
			Generator: &sdk.GeneratorInfo{Recipes: []string{"image.*", "video.*", "audio.*", "three_d.*", "3d.*", "world.create", "shader.create"}, Review: true},
			Feed:      &sdk.FeedInfo{Schemes: []string{trends.Scheme}},
			Publisher: &sdk.PublisherInfo{Targets: publishing.Targets},
			Metrics:   &sdk.MetricsInfo{SettleDays: metrics.SettleDays},
			Permissions: sdk.Permissions{
				Hosts: hosts,
				Credentials: []sdk.Credential{{
					Name:        "layer",
					Description: "A Layer Personal Access Token (pat_...), from Settings, Personal Access Tokens in the Layer app",
				}},
			},
			Config: configSchema,
		},
		Generator: generator{},
		Judge:     judge{},
		Storage:   projectStorage{},
		Feed:      feed{},
		Publisher: publisher{},
		Metrics:   metricsSource{},
	})
}

func main() {}

var configSchema = map[string]any{
	"type":     "object",
	"required": []string{"workspace"},
	"properties": map[string]any{
		"workspace":  map[string]any{"type": "string", "description": "The Layer workspace ID that runs and pays for generations"},
		"base_url":   map[string]any{"type": "string", "description": "Another Layer stack's API, instead of " + layer.DefaultBaseURL},
		"models":     map[string]any{"type": "object", "description": "Base model per modality (image, video, audio, three_d) or per tool (image.upscale), when an asset does not set params.model"},
		"batch_size": map[string]any{"type": "integer", "description": "Outputs per asset, 1 by default"},
		"session":    map[string]any{"type": "string", "description": "Session the runs appear under in the Layer app, orc by default"},
		"rules":      map[string]any{"type": "object", "description": "Scoring rule ID or name per test (test.brand), for tests whose rule is not named like the test"},
		"project":    map[string]any{"type": "string", "description": "A Layer project ID: the project that keeps the outputs when the project stores them with this plugin, whose scoring rules judge tests as well as the workspace's, and where people approve assets that ask for a review"},
		"publish": map[string]any{
			"type": "object",
			"description": "Where deliverables are published, by target pattern (meta.reels, meta.*): " +
				"{account: {ad_account_id: act_<id>, ad_set_id: <id>}, options: {page_id: <id>}, link: <URL>}. " +
				"Each one becomes a paused Meta ad in the ad set, for its owners to turn on",
		},
		"min_score": map[string]any{"type": "integer", "description": "The score from 0 to 100 a case must reach when its rule sets no threshold"},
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

// ---- Generator ----

type generator struct{}

func (generator) Submit(req sdk.Request) (sub *sdk.Submission, err error) {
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

	if err := checkReview(cfg, req); err != nil {
		return nil, err
	}

	made := newLedger(ctx, c, cfg)
	defer func() { err = made.failed(err) }()
	if req.Review != nil && len(req.Review.Outputs) > 0 {
		return submitReviewOfFiles(ctx, c, cfg, req, made)
	}

	sub, err = submitRun(ctx, c, cfg, req, in, made)
	if err != nil || req.Review == nil {
		return sub, err
	}

	// A person approves what the run makes: Poll opens the slot once the run
	// is done.
	run, _ := uuid.Parse(sub.Job)
	sub.Job = review.ReviewedRunJob(run, made.session, req.Node)

	return sub, nil
}

// submitRun starts the run that makes the asset, a tool's or a plain
// generation, and names the inference as the job.
func submitRun(ctx context.Context, c *layer.Client, cfg inference.Config, req sdk.Request, in inference.Request, made *ledger) (*sdk.Submission, error) {
	upload := uploader(ctx, c, cfg, made)

	if tool, ok := inference.ToolFor(in.Recipe); ok {
		run, err := inference.BuildTool(in, cfg, tool, upload, referenceSets(ctx, c, cfg, upload, made), toolSchema(ctx, c, cfg))
		if err != nil {
			return nil, protocolError(err)
		}
		return submitTool(ctx, c, cfg, req.Node, run, made)
	}
	if tool := inference.NearTool(in.Recipe); tool != "" {
		sdk.Log("warn", fmt.Sprintf("%s: recipe %s is not a Layer tool, so this is a plain generation; did you mean %s?", req.Node, in.Recipe, tool))
	}

	body, err := inference.Build(in, cfg, upload, referenceSets(ctx, c, cfg, upload, made), defaultModel(ctx, c, cfg))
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
	made.addRun(req.Node, run.InferenceId, run.SessionId)

	return &sdk.Submission{Job: run.InferenceId.String(), Resources: made.resources}, nil
}

func (generator) Poll(job string) (*sdk.Status, error) {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	j, err := review.Parse(job)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeNotFound, "%v", err)
	}

	switch j.Kind {
	case review.ReviewedRun:
		return pollReviewedRun(ctx, c, cfg, job, j)
	case review.Slot:
		return pollSlot(ctx, c, cfg, j)
	}

	status, _, err := pollRun(ctx, c, cfg, j.Inference)

	return status, err
}

// pollRun reads a run: running until Layer is done with it, then its files.
func pollRun(ctx context.Context, c *layer.Client, cfg inference.Config, id uuid.UUID) (*sdk.Status, *api.GetInferenceRunV2Output, error) {
	run, err := c.GetInference(ctx, cfg.Workspace, id)
	if err != nil {
		return nil, nil, protocolError(err)
	}

	done, err := layer.Done(run)
	if err != nil {
		return nil, nil, protocolError(err)
	}
	if !done {
		pollAfter := 2000
		if seconds, err := run.PollIntervalSeconds.Get(); err == nil && seconds > 0 {
			pollAfter = seconds * 1000
		}
		return sdk.Running(0, pollAfter), run, nil
	}

	if warning, err := run.ReferenceSetsWarning.Get(); err == nil && warning != "" {
		sdk.Log("warn", fmt.Sprintf("inference %s: %s", id, warning))
	}

	assets, _ := run.Outputs.Get()
	outputs := make([]sdk.Output, 0, len(assets))
	for _, a := range assets {
		outputs = append(outputs, sdk.Output{URL: a.Url, MediaType: a.ContentType})
	}

	return sdk.Done(outputs...), run, nil
}

func (generator) Cancel(job string) error {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return err
	}
	c, err := client(cfg)
	if err != nil {
		return err
	}

	j, err := review.Parse(job)
	if err != nil {
		return nil
	}
	if j.Kind != review.Run {
		return cancelReview(ctx, c, cfg, job, j)
	}

	return cancelRun(ctx, c, cfg, j.Inference)
}

func cancelRun(ctx context.Context, c *layer.Client, cfg inference.Config, id uuid.UUID) error {
	if err := c.CancelInference(ctx, cfg.Workspace, id); err != nil {
		return protocolError(err)
	}

	return nil
}

// ---- Helpers ----

// ledger collects what a call makes in Layer, to report to orc as
// resources: orc keeps them in the state and passes them back, so the plugin
// never has to find them in Layer again. Each one carries the URL where a
// person opens it in the Layer app, when the plugin can make one.
type ledger struct {
	resources []sdk.Resource
	app       func() links.App

	// session is the session of the last run reported, uuid.Nil when none.
	session uuid.UUID
}

func newLedger(ctx context.Context, c *layer.Client, cfg inference.Config) *ledger {
	return &ledger{app: appLinks(ctx, c, cfg)}
}

// failed adds what a call made to the error it ends with, so orc keeps it: a
// reference set made before a run was refused is used by the next build, not
// made again.
func (l *ledger) failed(err error) error {
	if err == nil || len(l.resources) == 0 {
		return err
	}

	var e *sdk.Error
	if !errors.As(protocolError(err), &e) {
		return err
	}
	withMade := *e
	withMade.Resources = l.resources

	return &withMade
}

func (l *ledger) add(of, key string, id uuid.UUID, link string) {
	l.resources = append(l.resources, sdk.Resource{Of: of, Key: key, ID: id.String(), URL: link})
}

// addFile reports a Layer file made for the store reference ref.
func (l *ledger) addFile(ref string, id uuid.UUID) {
	l.add(ref, "", id, l.app().File(id))
}

// addReferenceSet reports the reference set made for an entity.
func (l *ledger) addReferenceSet(node, key string, id uuid.UUID) {
	l.add(node, key, id, l.app().ReferenceSet(id))
}

// addRun reports the run that makes an asset, a plain generation or a tool's,
// linked to the session it runs in. It is there to open in Layer: orc passes
// it back with an asset that is an input, and the plugin does not read it.
func (l *ledger) addRun(node string, id uuid.UUID, session nullable.Nullable[uuid.UUID]) {
	var link string
	if s, err := session.Get(); err == nil {
		link = l.app().Session(s)
		l.session = s
	}
	l.add(node, "", id, link)
}

// appLinks returns the workspace in the Layer web app, looked up the first
// time a link is made. Links are a convenience: when the API is not a Layer
// stack's, or the workspace cannot be read, resources go without them.
func appLinks(ctx context.Context, c *layer.Client, cfg inference.Config) func() links.App {
	var (
		app  links.App
		once sync.Once
	)

	return func() links.App {
		once.Do(func() {
			root, ok := links.WebRoot(cfg.BaseURL)
			if !ok {
				return
			}

			resp, err := c.API.GetWorkspaceV2WithResponse(ctx, cfg.Workspace)
			if err == nil {
				err = layer.CheckResponse(resp.HTTPResponse, resp.Body)
			}
			if err != nil || resp.JSON200 == nil {
				sdk.Log("warn", fmt.Sprintf("reading workspace %s for links to the Layer app: %v", cfg.Workspace, err))
				return
			}
			app = links.New(root, resp.JSON200.Slug)
		})

		return app
	}
}

// uploader gives Layer a stored file and returns its file ID. A file orc
// recorded a Layer file for, such as an output the plugin stored or an input
// uploaded before, is used as it is. Otherwise the SDK starts an upload that
// names the file's hash, orc streams the content from its store, so it never
// passes through the plugin, and the new file is reported to orc.
func uploader(ctx context.Context, c *layer.Client, cfg inference.Config, made *ledger) inference.Uploader {
	return func(f inference.File) (uuid.UUID, error) {
		if id, err := uuid.Parse(f.ID); err == nil {
			return id, nil
		}

		sum, err := storage.Hash(f.Ref)
		if err != nil {
			return uuid.Nil, err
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

		made.addFile(f.Ref, upload.FileID)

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

// referenceSets returns an entity's reference set: the one orc recorded for
// this version of the entity, or a new one made from its images and reported
// to orc. A recorded set that Layer no longer has is made again.
func referenceSets(ctx context.Context, c *layer.Client, cfg inference.Config, upload inference.Uploader, made *ledger) inference.ReferenceSets {
	return func(e inference.Entity) (uuid.UUID, error) {
		if id, ok := e.RecordedSet(); ok {
			usable, err := checkReferenceSet(ctx, c, cfg, e, id)
			if err != nil || usable {
				return id, err
			}
			sdk.Log("info", fmt.Sprintf("%s: reference set %s is gone from Layer; making it again", e.Node, id))
		}

		id, err := createReferenceSet(ctx, c, cfg, e, upload)
		if err != nil {
			return uuid.Nil, err
		}
		sdk.Log("info", fmt.Sprintf("%s: created reference set %q (%s)", e.Node, e.SetName(), id))
		made.addReferenceSet(e.Node, e.Key, id)

		return id, nil
	}
}

// checkReferenceSet reports whether a recorded set is still in Layer. An
// archived one stops the build: someone archived it on purpose.
func checkReferenceSet(ctx context.Context, c *layer.Client, cfg inference.Config, e inference.Entity, id uuid.UUID) (bool, error) {
	resp, err := c.API.GetReferenceSetWithResponse(ctx, cfg.Workspace, id)
	if err != nil {
		return false, err
	}
	if resp.StatusCode() == http.StatusNotFound {
		return false, nil
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return false, err
	}

	if resp.JSON200.Status == api.GetReferenceSetOutputStatusArchived {
		return false, &inference.InputError{Err: fmt.Errorf(
			"the reference set for %s (%s) is archived in Layer: restore it, or change the entity's images to make a new one",
			e.Node, id,
		)}
	}

	return true, nil
}

// createReferenceSet uploads the entity's images and makes its set.
func createReferenceSet(ctx context.Context, c *layer.Client, cfg inference.Config, e inference.Entity, upload inference.Uploader) (uuid.UUID, error) {
	fileIDs := make([]uuid.UUID, 0, len(e.Files))
	for _, f := range e.Files {
		id, err := upload(f)
		if err != nil {
			return uuid.Nil, fmt.Errorf("uploading %s: %w", f.Ref, err)
		}
		fileIDs = append(fileIDs, id)
	}

	body := api.CreateReferenceSetV2JSONRequestBody{
		Name:     e.SetName(),
		Category: api.CreateReferenceSetRequestCategory(e.Category),
		FileIds:  &fileIDs,
	}
	if description := e.SetDescription(); description != "" {
		body.Description = nullable.NewNullableWithValue(description)
	}

	resp, err := c.API.CreateReferenceSetV2WithResponse(ctx, cfg.Workspace, &api.CreateReferenceSetV2Params{}, body)
	if err != nil {
		return uuid.Nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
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
func idempotencyKey(node string, body any) string {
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
