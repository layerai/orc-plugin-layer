//go:build wasip1

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/metrics"
)

// metricsSource reads how the deliverables this plugin published did: Layer's
// daily results of its channel exports, as the network reports them. Layer
// reads Meta ads today; the results come back by the name orc issued.
type metricsSource struct{}

func (metricsSource) Fetch(req sdk.MetricsRequest) ([]sdk.MetricsRow, error) {
	if len(req.Names) == 0 {
		return nil, nil
	}

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	var (
		rows    []sdk.MetricsRow
		skipped = map[string]bool{}
	)
	for _, span := range metrics.Spans(req.Period.Start, req.Period.End, time.Now()) {
		params := &api.ListChannelExportResultsV2Params{
			Since: openapi_types.Date{Time: span.Since},
			Until: openapi_types.Date{Time: span.Until},
		}
		resp, err := c.API.ListChannelExportResultsV2WithResponse(context.Background(), cfg.Workspace, params)
		if err != nil {
			return nil, protocolError(err)
		}
		if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
			return nil, protocolError(err)
		}
		if resp.JSON200 == nil {
			return nil, sdk.Errorf(sdk.CodeInternal, "Layer returned %d with no results", resp.StatusCode())
		}

		found, left, err := metrics.Rows(*resp.JSON200, req.Names)
		if err != nil {
			return nil, sdk.Errorf(sdk.CodeInternal, "reading Layer's results: %v", err)
		}
		for _, name := range left {
			skipped[name] = true
		}
		for _, r := range found {
			rows = append(rows, sdk.MetricsRow{
				Name:       r.Name,
				ExternalID: r.ExternalID,
				Period:     sdk.Period{Start: r.Start, End: r.End},
				Dimensions: r.Dimensions,
				Metrics:    r.Metrics,
			})
		}
	}

	if len(skipped) > 0 {
		names := make([]string, 0, len(skipped))
		for name := range skipped {
			names = append(names, name)
		}
		sdk.Log("warn", fmt.Sprintf("Layer reports %s, which cannot be summed; left out", strings.Join(names, ", ")))
	}

	return rows, nil
}
