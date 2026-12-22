//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/review"
)

// A person approves an asset in a Layer slot: a place in the project that
// offers files and waits for a person to fill it with the one they approve,
// in the slot's session. orc shows the slot's link and polls until it is
// filled, and builds what is made from the asset only then.

// slotPollMS is how often orc reads a slot: people take minutes, not seconds.
const slotPollMS = 15000

// reviewProject is the project that holds the slots: reviews need one.
func reviewProject(cfg inference.Config, node string) (uuid.UUID, error) {
	if cfg.Project == nil {
		return uuid.Nil, sdk.Errorf(sdk.CodeInvalidInput,
			"%s asks for a review, which Layer runs in a project: set config.project to a Layer project ID", node)
	}

	return *cfg.Project, nil
}

// checkReview refuses a review Layer cannot run, before anything is paid for.
func checkReview(cfg inference.Config, req sdk.Request) error {
	if req.Review == nil {
		return nil
	}
	if req.Review.Mode != sdk.ReviewApprove {
		return sdk.Errorf(sdk.CodeInvalidInput, "%s asks for a review %q; Layer runs approve", req.Node, req.Review.Mode)
	}
	_, err := reviewProject(cfg, req.Node)

	return err
}

// submitReviewOfFiles offers the files orc already has for the asset in a new
// slot. Files orc recorded a Layer file for are offered as they are; others
// are uploaded first.
func submitReviewOfFiles(ctx context.Context, c *layer.Client, cfg inference.Config, req sdk.Request, made *ledger) (*sdk.Submission, error) {
	project, err := reviewProject(cfg, req.Node)
	if err != nil {
		return nil, err
	}

	upload := uploader(ctx, c, cfg, made)
	files := make([]uuid.UUID, 0, len(req.Review.Outputs))
	for _, f := range req.Review.Outputs {
		id, err := upload(inference.File{Ref: f.Ref, Size: f.Size, MediaType: f.MediaType, ID: f.ID})
		if err != nil {
			return nil, protocolError(fmt.Errorf("uploading %s for its review: %w", f.Ref, err))
		}
		files = append(files, id)
	}

	ref := review.SlotRef(req.Node, files)
	session, err := reviewSession(ctx, c, cfg, project, req.Node, ref)
	if err != nil {
		return nil, protocolError(err)
	}

	slot, err := openSlot(ctx, c, cfg, project, req.Node, ref, session, files)
	if err != nil {
		return nil, protocolError(err)
	}
	sdk.Log("info", fmt.Sprintf("%s: waiting for a person to approve one of %d files at %s", req.Node, len(files), slotURL(slot)))
	made.add(req.Node, "", slot.Id, slotURL(slot))

	return &sdk.Submission{Job: review.SlotJob(slot.Id), Resources: made.resources}, nil
}

// reviewSession makes the session a review of files orc already has runs in,
// so the slot has a page to open. The ref makes a retry return the same one.
func reviewSession(ctx context.Context, c *layer.Client, cfg inference.Config, project uuid.UUID, node, ref string) (uuid.UUID, error) {
	key := ref
	resp, err := c.API.CreateSessionWithResponse(ctx, cfg.Workspace, &api.CreateSessionParams{IdempotencyKey: &key}, api.CreateSessionBody{
		Name:      "Review " + node,
		ProjectId: nullable.NewNullableWithValue(project),
	})
	if err != nil {
		return uuid.Nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return uuid.Nil, err
	}

	if resp.JSON201 != nil {
		return resp.JSON201.SessionId, nil
	}

	return uuid.Nil, errors.New("layer: the new session's response had no body")
}

// openSlot opens the slot with this ref, or returns the open one: Layer
// keeps one open slot per ref in a project.
func openSlot(ctx context.Context, c *layer.Client, cfg inference.Config, project uuid.UUID, node, ref string, session uuid.UUID, files []uuid.UUID) (*api.SlotOutput, error) {
	body := api.CreateSlotJSONRequestBody{
		Label:       node,
		Description: nullable.NewNullableWithValue(review.Description(node)),
		Ref:         nullable.NewNullableWithValue(ref),
		FileIds:     &files,
	}
	if session != uuid.Nil {
		body.SessionId = nullable.NewNullableWithValue(session)
	}

	resp, err := c.API.CreateSlotWithResponse(ctx, cfg.Workspace, project, &api.CreateSlotParams{}, body)
	if err != nil {
		return nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, err
	}

	switch {
	case resp.JSON201 != nil:
		return resp.JSON201, nil
	case resp.JSON200 != nil:
		return resp.JSON200, nil
	}

	return nil, errors.New("layer: the new slot's response had no body")
}

// pollReviewedRun follows a run whose files a person approves: running until
// the run is done, then its slot, opened the first time it is needed.
func pollReviewedRun(ctx context.Context, c *layer.Client, cfg inference.Config, job string, j review.Job) (*sdk.Status, error) {
	project, err := reviewProject(cfg, j.Node)
	if err != nil {
		return nil, err
	}

	slot, err := slotOfRun(ctx, c, cfg, project, job)
	if err != nil {
		return nil, protocolError(err)
	}
	if slot != nil {
		return slotStatus(ctx, c, cfg, j.Node, slot)
	}

	status, run, err := pollRun(ctx, c, cfg, j.Inference)
	if err != nil || status.State != sdk.StateDone {
		return status, err
	}

	assets, _ := run.Outputs.Get()
	files := make([]uuid.UUID, 0, len(assets))
	for _, a := range assets {
		files = append(files, a.FileId)
	}
	if len(files) == 0 {
		return nil, sdk.Errorf(sdk.CodeRejected, "inference %s made no files to approve", j.Inference)
	}

	slot, err = openSlot(ctx, c, cfg, project, j.Node, job, j.Session, files)
	if err != nil {
		return nil, protocolError(err)
	}
	sdk.Log("info", fmt.Sprintf("%s: waiting for a person to approve one of %d files at %s", j.Node, len(files), slotURL(slot)))

	return slotStatus(ctx, c, cfg, j.Node, slot)
}

// slotOfRun returns the newest slot opened for the run, nil when none is.
func slotOfRun(ctx context.Context, c *layer.Client, cfg inference.Config, project uuid.UUID, job string) (*api.SlotOutput, error) {
	limit := 1
	resp, err := c.API.ListSlotsWithResponse(ctx, cfg.Workspace, project, &api.ListSlotsParams{Ref: &job, Limit: &limit})
	if err != nil {
		return nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, err
	}
	if resp.JSON200 == nil || len(resp.JSON200.Slots) == 0 {
		return nil, nil
	}

	return &resp.JSON200.Slots[0], nil
}

// pollSlot follows a slot that offers files orc already has.
func pollSlot(ctx context.Context, c *layer.Client, cfg inference.Config, j review.Job) (*sdk.Status, error) {
	project, err := reviewProject(cfg, "the asset")
	if err != nil {
		return nil, err
	}

	resp, err := c.API.GetSlotWithResponse(ctx, cfg.Workspace, project, j.Slot)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}

	return slotStatus(ctx, c, cfg, resp.JSON200.Label, resp.JSON200)
}

// slotStatus is what a slot means to orc: waiting while it is open, the file
// a person approved once filled, and a failure once canceled.
func slotStatus(ctx context.Context, c *layer.Client, cfg inference.Config, node string, slot *api.SlotOutput) (*sdk.Status, error) {
	switch slot.Status {
	case api.Open:
		url := slotURL(slot)
		if url == "" {
			return nil, sdk.Errorf(sdk.CodeInternal, "slot %s for %s has no session to open in Layer", slot.Id, node)
		}
		return sdk.Waiting(url, review.Message(node), slotPollMS), nil

	case api.Filled:
		id, err := slot.FilledFileId.Get()
		if err != nil {
			return nil, sdk.Errorf(sdk.CodeForbidden, "slot %s for %s was filled with a file this token cannot read", slot.Id, node)
		}
		file, err := getFile(ctx, c, cfg, id)
		if err != nil {
			return nil, protocolError(err)
		}
		by := ""
		if who, err := slot.FilledById.Get(); err == nil {
			by = who.String()
		}
		sdk.Log("info", fmt.Sprintf("%s: approved in Layer: file %s", node, id))
		return sdk.Approved(by, sdk.Output{URL: file.Url, MediaType: file.ContentType}), nil
	}

	return nil, sdk.Errorf(sdk.CodeRejected, "the review of %s was canceled in Layer (slot %s)", node, slot.Id)
}

func getFile(ctx context.Context, c *layer.Client, cfg inference.Config, id uuid.UUID) (*api.FileOutput, error) {
	resp, err := c.API.GetFileV2WithResponse(ctx, cfg.Workspace, id)
	if err != nil {
		return nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, err
	}

	return resp.JSON200, nil
}

func slotURL(slot *api.SlotOutput) string {
	url, _ := slot.Url.Get()
	return url
}

// cancelReview ends a review orc stopped waiting for: the run, when it is
// still going, and any open slot. A filled slot stays filled.
func cancelReview(ctx context.Context, c *layer.Client, cfg inference.Config, job string, j review.Job) error {
	project, err := reviewProject(cfg, j.Node)
	if err != nil {
		return err
	}

	switch j.Kind {
	case review.Slot:
		return cancelSlot(ctx, c, cfg, project, j.Slot)

	case review.ReviewedRun:
		slot, err := slotOfRun(ctx, c, cfg, project, job)
		if err != nil {
			return protocolError(err)
		}
		if slot == nil {
			return cancelRun(ctx, c, cfg, j.Inference)
		}
		return cancelSlot(ctx, c, cfg, project, slot.Id)
	}

	return nil
}

func cancelSlot(ctx context.Context, c *layer.Client, cfg inference.Config, project, id uuid.UUID) error {
	resp, err := c.API.CancelSlotWithResponse(ctx, cfg.Workspace, project, id, &api.CancelSlotParams{})
	if err != nil {
		return protocolError(err)
	}
	if resp.StatusCode() == http.StatusConflict {
		return nil
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return protocolError(err)
	}

	return nil
}
