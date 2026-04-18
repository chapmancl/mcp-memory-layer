//go:build !memonly

package tools

import (
	"context"

	"gomcp/mongo"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/mark3labs/mcp-go/mcp"
)

// AggregateQueryHandler executes a MongoDB aggregation pipeline.
// If Pipeline is set in ToolDef, it is used as a template with {{param}} substitution.
// Otherwise the caller must supply a "pipeline" argument.
// Collection may be pinned or passed by the caller.
type AggregateQueryHandler struct{ BaseHandler }

func (h AggregateQueryHandler) HandlerType() string { return "aggregate_query" }

func (h AggregateQueryHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	collection := tool.Collection
	if collection == "" {
		var err error
		collection, err = req.RequireString("collection")
		if err != nil {
			return mcp.NewToolResultError("collection is required: " + err.Error()), nil
		}
	}

	// Gather all caller arguments for template substitution.
	args := req.GetArguments()

	var pipeline []bson.Raw

	if len(tool.Pipeline) > 0 {
		// Pinned pipeline — apply {{param}} substitution.
		var err error
		pipeline, err = h.ApplyTemplateToStages(tool.Pipeline, args)
		if err != nil {
			return mcp.NewToolResultError("pipeline template error: " + err.Error()), nil
		}
	} else {
		// Caller-supplied pipeline (raw JSON array).
		rawPipeline, err := req.RequireString("pipeline")
		if err != nil {
			return mcp.NewToolResultError("pipeline is required when not pinned: " + err.Error()), nil
		}
		if err := bson.UnmarshalExtJSON([]byte(rawPipeline), true, &pipeline); err != nil {
			return mcp.NewToolResultError("invalid pipeline JSON: " + err.Error()), nil
		}
	}

	var limit *int
	if l := req.GetInt("limit", 0); l > 0 {
		limit = &l
	}

	results, err := mc.AggPipeline(ctx, tool.Database, collection, pipeline, limit)
	if err != nil {
		return mcp.NewToolResultError("aggregate_query failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(map[string]any{
		"results": results,
		"count":   len(results),
	})), nil
}

func init() { Register(AggregateQueryHandler{}) }
