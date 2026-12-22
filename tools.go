//go:build wasip1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
)

// toolSchema reads what a tool takes on a model from Layer.
func toolSchema(ctx context.Context, c *layer.Client, cfg inference.Config) inference.ReadToolSchema {
	return func(tool, model string) (inference.ToolSchema, error) {
		var schema inference.ToolSchema

		params := &api.GetInferenceToolSchemaParams{}
		if model != "" {
			params.BaseModelId = &model
		}

		resp, err := c.API.GetInferenceToolSchemaWithResponse(ctx, cfg.Workspace, tool, params)
		if err != nil {
			return schema, err
		}
		if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
			return schema, err
		}
		if err := json.Unmarshal(resp.Body, &schema); err != nil {
			return schema, fmt.Errorf("reading the schema of %s: %w", tool, err)
		}

		return schema, nil
	}
}

// submitTool prices a tool's run, refuses it above config.max_creative_units,
// and starts it. The run is an inference like any other, so Poll and Cancel
// follow it.
func submitTool(ctx context.Context, c *layer.Client, cfg inference.Config, node string, run inference.ToolRun, made *ledger) (*sdk.Submission, error) {
	price, err := estimateTool(ctx, c, cfg, run)
	if err != nil {
		return nil, protocolError(err)
	}

	key := idempotencyKey(node, run)
	resp, err := c.API.RunInferenceToolWithResponse(ctx, cfg.Workspace, run.Tool, &api.RunInferenceToolParams{IdempotencyKey: &key}, run.Body)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}
	if resp.JSON202 == nil {
		return nil, protocolError(errors.New("layer: the tool run's response had no body"))
	}

	started := resp.JSON202
	sdk.Log("info", fmt.Sprintf("%s: started %s, inference %s on %s, estimated at %.2f CU", node, run.Tool, started.InferenceId, started.BaseModelId, price))
	made.addRun(node, started.InferenceId, started.SessionId)

	return &sdk.Submission{Job: started.InferenceId.String(), Resources: made.resources}, nil
}

func estimateTool(ctx context.Context, c *layer.Client, cfg inference.Config, run inference.ToolRun) (float64, error) {
	var req api.EstimateInferenceToolPriceInput
	if err := remarshal(run.Body, &req); err != nil {
		return 0, sdk.Errorf(sdk.CodeInternal, "building the price estimate: %v", err)
	}

	resp, err := c.API.EstimateInferenceToolPriceWithResponse(ctx, cfg.Workspace, run.Tool, &api.EstimateInferenceToolPriceParams{}, req)
	if err != nil {
		return 0, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return 0, err
	}
	if resp.JSON200 == nil {
		return 0, errors.New("layer: the price estimate had no body")
	}

	price := resp.JSON200.EstimatedPriceCreativeUnits
	model, _ := run.Body.BaseModelId.Get()

	return price, inference.CheckPrice(run.Tool+" on "+model, price, cfg.MaxCreativeUnits)
}
