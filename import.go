//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/links"
	"github.com/layerai/orc-plugin-layer/internal/storage"
)

// Import adopts what a team already made in Layer as an asset's output, for
// an Import declaration or orc state import. The ID is an inference's, whose
// outputs become the asset's, or a file's, which becomes its one output. An
// inference still running is returned as the job, and orc polls it like one
// it submitted. Nothing is generated and nothing is charged.
//
// Each output Layer knows the SHA-256 of is reported under that hash, so an
// asset built from it later uses the Layer file instead of uploading it again.
func (generator) Import(req sdk.ImportRequest) (*sdk.Submission, error) {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	id, err := inference.ImportID(req.ID)
	if err != nil {
		return nil, protocolError(err)
	}
	if _, err := inference.Modality(req.Recipe); err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	run, err := c.GetInference(ctx, cfg.Workspace, id)
	switch {
	case err == nil:
		return importInference(ctx, c, cfg, req, run)
	case !isNotFound(err):
		return nil, protocolError(err)
	}

	files, err := readFiles(ctx, c, cfg.Workspace, []uuid.UUID{id})
	if err != nil {
		return nil, protocolError(err)
	}
	if len(files) == 0 {
		return nil, sdk.Errorf(sdk.CodeNotFound, "Layer workspace %s has no inference or file %s", cfg.Workspace, id)
	}

	return importFiles(req, files, fmt.Sprintf("file %s", id), appLinks(ctx, c, cfg))
}

// importInference adopts an inference's outputs, or returns it as the job
// while it runs.
func importInference(ctx context.Context, c *layer.Client, cfg inference.Config, req sdk.ImportRequest, run *api.GetInferenceRunV2Output) (*sdk.Submission, error) {
	done, err := layer.Done(run)
	if err != nil {
		return nil, protocolError(err)
	}
	if !done {
		sdk.Log("info", fmt.Sprintf("%s: importing inference %s, which is still running", req.Node, run.InferenceId))
		return &sdk.Submission{Job: run.InferenceId.String()}, nil
	}

	outputs, _ := run.Outputs.Get()
	if len(outputs) == 0 {
		return nil, sdk.Errorf(sdk.CodeRejected, "Layer inference %s finished with no outputs to import", run.InferenceId)
	}

	ids := make([]uuid.UUID, 0, len(outputs))
	for _, out := range outputs {
		ids = append(ids, out.FileId)
	}
	files, err := readFiles(ctx, c, cfg.Workspace, ids)
	if err != nil {
		return nil, protocolError(err)
	}

	// Keep the inference's order: Layer reads files back in any order.
	byID := map[uuid.UUID]api.FileOutput{}
	for _, f := range files {
		byID[f.FileId] = f
	}
	ordered := make([]api.FileOutput, 0, len(outputs))
	for _, out := range outputs {
		f, ok := byID[out.FileId]
		if !ok {
			// A file Layer will not read back is still at the inference's URL.
			f = api.FileOutput{FileId: out.FileId, ContentType: out.ContentType, Url: out.Url, Status: api.FileProcessingStatusReady}
		}
		ordered = append(ordered, f)
	}

	return importFiles(req, ordered, fmt.Sprintf("inference %s", run.InferenceId), appLinks(ctx, c, cfg))
}

// importFiles makes ready Layer files the asset's outputs.
func importFiles(req sdk.ImportRequest, files []api.FileOutput, what string, app func() links.App) (*sdk.Submission, error) {
	sub := &sdk.Submission{}
	for _, f := range files {
		switch f.Status {
		case api.FileProcessingStatusReady:
		case api.FileProcessingStatusUploading, api.FileProcessingStatusProcessing:
			return nil, &sdk.Error{Code: sdk.CodeUnavailable, Message: fmt.Sprintf("Layer is still processing file %s", f.FileId), Retryable: true}
		default:
			return nil, sdk.Errorf(sdk.CodeRejected, "Layer file %s is %s and cannot be imported", f.FileId, f.Status)
		}

		if err := inference.CheckImported(req.Node, req.Recipe, f.FileId.String(), f.ContentType); err != nil {
			return nil, protocolError(err)
		}

		sub.Outputs = append(sub.Outputs, sdk.Output{URL: f.Url, MediaType: f.ContentType})
		if sum, err := f.Sha256.Get(); err == nil && sum != "" {
			sub.Resources = append(sub.Resources, sdk.Resource{Of: storage.Ref(sum), ID: f.FileId.String(), URL: app().File(f.FileId)})
		}
	}

	sdk.Log("info", fmt.Sprintf("%s: imported %s, %d file(s)", req.Node, what, len(sub.Outputs)))

	return sub, nil
}

func isNotFound(err error) bool {
	var apiErr *layer.Error

	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}
