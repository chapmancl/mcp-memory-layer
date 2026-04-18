//go:build !memonly

package tools

import (
	"context"
	"fmt"

	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
)

// VectorSearchHandler performs Atlas $vectorSearch using AI embeddings.
// Requires: Index, Collection in ToolDef.
// Collection is always pinned — excluded from MCP schema.
type VectorSearchHandler struct{ BaseHandler }

func (h VectorSearchHandler) HandlerType() string { return "vector_search" }

func (h VectorSearchHandler) ValidateToolDef(tool mongo.ToolDef) error {
	if tool.Index == "" {
		return fmt.Errorf("vector_search requires 'index' in config")
	}
	if tool.Collection == "" {
		return fmt.Errorf("vector_search requires 'collection' in config (always pinned)")
	}
	return nil
}

func (h VectorSearchHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	queryText, err := req.RequireString("query_text")
	if err != nil {
		return mcp.NewToolResultError("query_text is required: " + err.Error()), nil
	}

	limit := req.GetInt("limit", 10)
	numCandidates := req.GetInt("num_candidates", 100)

	var filters any
	if v, ok := req.GetArguments()["filters"]; ok {
		filters = v
	}

	// Generate embedding from query text.
	vector, err := mc.GenerateEmbedding(ctx, queryText)
	if err != nil {
		return mcp.NewToolResultError("embedding failed: " + err.Error()), nil
	}

	results, err := mc.VectorSearch(ctx,
		tool.Database, tool.Collection, tool.Index,
		vector, filters, limit, numCandidates, tool.Projection,
	)
	if err != nil {
		return mcp.NewToolResultError("vector_search failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(map[string]any{
		"results": results,
		"count":   len(results),
		"query_info": map[string]any{
			"limit":          limit,
			"num_candidates": numCandidates,
		},
	})), nil
}

func init() { Register(VectorSearchHandler{}) }
