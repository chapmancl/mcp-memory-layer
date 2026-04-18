//go:build !memonly

package tools

import (
	"context"

	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
)

// GetUniqueValuesHandler returns the distinct values for a field in a collection.
// Collection and field may be provided by the caller or pinned in config.
type GetUniqueValuesHandler struct{ BaseHandler }

func (h GetUniqueValuesHandler) HandlerType() string { return "get_unique_values" }

func (h GetUniqueValuesHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	// If collection is pinned, use it; otherwise require from caller.
	collection := tool.Collection
	if collection == "" {
		var err error
		collection, err = req.RequireString("collection")
		if err != nil {
			return mcp.NewToolResultError("collection is required: " + err.Error()), nil
		}
	}

	field, err := req.RequireString("field")
	if err != nil {
		return mcp.NewToolResultError("field is required: " + err.Error()), nil
	}

	values, err := mc.GetUniqueValues(ctx, tool.Database, collection, field)
	if err != nil {
		return mcp.NewToolResultError("get_unique_values failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(map[string]any{
		"field":  field,
		"values": values,
		"count":  len(values),
	})), nil
}

func init() { Register(GetUniqueValuesHandler{}) }
