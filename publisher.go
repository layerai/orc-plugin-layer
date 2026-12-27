//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/publishing"
)

// publisher ships deliverables as Layer channel exports: a meta.* deliverable
// becomes a paused ad in the ad set config.publish names, and a google_ads.*
// one a paused Demand Gen ad in the ad group it names, under orc's creative
// name. A new version names the old one's export as the one it
// replaces, and Layer takes the old ad down once the new one is up.
type publisher struct{}

// publishPollMS is how long orc waits between polls of a channel export.
const publishPollMS = 5000

func (publisher) Publish(req sdk.PublishRequest) (sub *sdk.PublishSubmission, err error) {
	ctx := context.Background()

	var r publishing.Request
	if err := remarshal(req, &r); err != nil {
		return nil, sdk.Errorf(sdk.CodeInternal, "reading the request: %v", err)
	}
	if err := r.Check(); err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	destinations, err := publishConfig()
	if err != nil {
		return nil, err
	}
	destination, err := destinations.For(r.Target.ID)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	// The files go to Layer first, unless Layer holds them already, as the
	// project's storage or from an earlier publish.
	made := newLedger(ctx, c, cfg)
	defer func() { err = made.failed(err) }()
	upload := uploader(ctx, c, cfg, made)
	fileIDs := make([]uuid.UUID, 0, len(r.Files))
	for _, f := range r.Files {
		id, err := upload(inference.File{Ref: f.Ref, Size: f.Size, MediaType: f.MediaType, ID: f.ID})
		if err != nil {
			return nil, protocolError(fmt.Errorf("uploading %s: %w", f.Ref, err))
		}
		fileIDs = append(fileIDs, id)
	}

	body, skipped, err := publishing.Body(r, destination, fileIDs)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}
	if len(skipped) > 0 {
		sdk.Log("warn", fmt.Sprintf("%s: %s have no place for %s; published without it", r.Deliverable, r.NetworkName(), strings.Join(skipped, ", ")))
	}

	key := publishing.IdempotencyKey(r)
	resp, err := c.API.CreateChannelExportV2WithResponse(ctx, cfg.Workspace, &api.CreateChannelExportV2Params{IdempotencyKey: &key}, body)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}
	export := resp.JSON202
	if export == nil {
		return nil, sdk.Errorf(sdk.CodeInternal, "Layer returned %d with no channel export", resp.StatusCode())
	}

	sdk.Log("info", fmt.Sprintf("%s: started channel export %s to %s as %q", r.Deliverable, export.ChannelExportId, r.Target.ID, r.Creative))

	// A retried publish can find the export already up.
	switch o := publishing.Status(*export); {
	case o.Err != nil:
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", o.Err)
	case o.Done:
		return &sdk.PublishSubmission{Published: &sdk.Published{ExternalID: o.ExternalID, URL: o.URL, Name: o.Name}, Resources: made.resources}, nil
	}

	return &sdk.PublishSubmission{Job: export.ChannelExportId.String(), Resources: made.resources}, nil
}

func (publisher) Poll(job string) (*sdk.PublishStatus, error) {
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
		return nil, sdk.Errorf(sdk.CodeNotFound, "job %q is not a Layer channel export ID", job)
	}

	resp, err := c.API.GetChannelExportV2WithResponse(context.Background(), cfg.Workspace, id)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}

	o := publishing.Status(*resp.JSON200)
	switch {
	case o.Err != nil:
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", o.Err)
	case o.Done:
		if adID, _ := resp.JSON200.ExternalId.Get(); adID != "" {
			sdk.Log("info", fmt.Sprintf("channel export %s is up on the network as %s, paused until its owners turn it on", job, adID))
		}
		return sdk.PublishedAs(sdk.Published{ExternalID: o.ExternalID, URL: o.URL, Name: o.Name}), nil
	}

	return sdk.Publishing(publishPollMS), nil
}

// Retire takes a channel export down: on Meta ads Layer pauses the ad, never
// deletes it. Layer does it in the background; an export already gone from
// Layer has nothing left to take down.
func (publisher) Retire(req sdk.RetireRequest) error {
	cfg, err := config()
	if err != nil {
		return err
	}
	c, err := client(cfg)
	if err != nil {
		return err
	}

	id, err := uuid.Parse(req.ExternalID)
	if err != nil {
		return sdk.Errorf(sdk.CodeInvalidInput, "%s: %q is not a Layer channel export ID", req.Deliverable, req.ExternalID)
	}

	key := publishing.RetireKey(req.ExternalID)
	resp, err := c.API.RetireChannelExportV2WithResponse(context.Background(), cfg.Workspace, id, &api.RetireChannelExportV2Params{IdempotencyKey: &key})
	if err != nil {
		return protocolError(err)
	}
	if resp.StatusCode() == http.StatusNotFound {
		sdk.Log("warn", fmt.Sprintf("%s: channel export %s is gone from Layer; nothing to take down", req.Deliverable, id))
		return nil
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		var layerErr *layer.Error
		if errors.As(err, &layerErr) && layerErr.ErrorCode == "CHANNEL_EXPORT_NOT_RETIRABLE" {
			return sdk.Errorf(sdk.CodeInvalidInput, "%s: Layer cannot take channel export %s down (%s); remove it on the network by hand", req.Deliverable, id, layerErr.Detail)
		}
		return protocolError(err)
	}

	sdk.Log("info", fmt.Sprintf("%s: retiring channel export %s", req.Deliverable, id))

	return nil
}

// publishConfig reads config.publish.
func publishConfig() (publishing.Config, error) {
	raw, _ := sdk.Config("publish")
	c, err := publishing.ParseConfig(raw)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%v", err)
	}

	return c, nil
}
