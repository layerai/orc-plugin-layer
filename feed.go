//go:build wasip1

package main

import (
	"context"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/trends"
)

// ---- Feed ----

type feed struct{}

// Resolve reads the trends a layer://trends source names, page by page up
// to its limit.
func (feed) Resolve(req sdk.FeedRequest) (any, error) {
	ctx := context.Background()

	q, err := trends.Parse(req.Source)
	if err != nil {
		return nil, protocolError(err)
	}

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	params := q.Params()
	var items []trends.Trend
	for len(items) < q.Limit {
		resp, err := c.API.ListTrendsWithResponse(ctx, cfg.Workspace, params)
		if err != nil {
			return nil, protocolError(err)
		}
		if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
			return nil, protocolError(err)
		}

		items = append(items, trends.Snapshot(resp.JSON200.Trends)...)

		next, err := resp.JSON200.Pagination.NextCursor.Get()
		if !resp.JSON200.Pagination.HasMoreResults || err != nil || next == "" {
			break
		}
		params.Cursor = &next
	}
	if len(items) > q.Limit {
		items = items[:q.Limit]
	}

	sdk.Log("info", req.Feed+": "+q.String())

	return items, nil
}
