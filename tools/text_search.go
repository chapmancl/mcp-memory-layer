//go:build !memonly

package tools

import (
	"context"
	"fmt"

	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
)

// TextSearchHandler performs Atlas $search (text/full-text).
// Requires: Index, Collection — both always pinned.
type TextSearchHandler struct{ BaseHandler }

func (h TextSearchHandler) HandlerType() string { return "text_search" }

func (h TextSearchHandler) ValidateToolDef(tool mongo.ToolDef) error {
	if tool.Index == "" {
		return fmt.Errorf("text_search requires 'index' in config")
	}
	if tool.Collection == "" {
		return fmt.Errorf("text_search requires 'collection' in config (always pinned)")
	}
	return nil
}

func (h TextSearchHandler) Handle(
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

	results, err := mc.TextSearch(ctx,
		tool.Database, tool.Collection, tool.Index,
		queryText, limit, tool.Projection,
	)
	if err != nil {
		return mcp.NewToolResultError("text_search failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(map[string]any{
		"results": results,
		"count":   len(results),
		"query_info": map[string]any{
			"query_text": queryText,
			"limit":      limit,
		},
	})), nil
}

func init() { Register(TextSearchHandler{}) }
