//go:build !memonly

package tools

import (
	"context"

	"gomcp/mongo"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/mark3labs/mcp-go/mcp"
)

// UpsertDocumentHandler performs a MongoDB updateOne with upsert=true.
// Filter and Update may be pre-defined in ToolDef with {{param}} substitution,
// or fully supplied by the caller as JSON strings.
// Collection may be pinned or passed by the caller.
type UpsertDocumentHandler struct{ BaseHandler }

func (h UpsertDocumentHandler) HandlerType() string { return "upsert_document" }

func (h UpsertDocumentHandler) Handle(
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

	// Resolve filter.
	var filter bson.Raw
	if len(tool.Filter) > 0 {
		var err error
		filter, err = h.ApplyTemplate(tool.Filter, args)
		if err != nil {
			return mcp.NewToolResultError("filter template error: " + err.Error()), nil
		}
	} else {
		rawFilter, err := req.RequireString("filter")
		if err != nil {
			return mcp.NewToolResultError("filter is required when not pinned: " + err.Error()), nil
		}
		if err := bson.UnmarshalExtJSON([]byte(rawFilter), true, &filter); err != nil {
			return mcp.NewToolResultError("invalid filter JSON: " + err.Error()), nil
		}
	}

	// Resolve update.
	var update bson.Raw
	if len(tool.Update) > 0 {
		var err error
		update, err = h.ApplyTemplate(tool.Update, args)
		if err != nil {
			return mcp.NewToolResultError("update template error: " + err.Error()), nil
		}
	} else {
		rawUpdate, err := req.RequireString("update")
		if err != nil {
			return mcp.NewToolResultError("update is required when not pinned: " + err.Error()), nil
		}
		if err := bson.UnmarshalExtJSON([]byte(rawUpdate), true, &update); err != nil {
			return mcp.NewToolResultError("invalid update JSON: " + err.Error()), nil
		}
	}

	result, err := mc.UpsertDocument(ctx, tool.Database, collection, filter, update)
	if err != nil {
		return mcp.NewToolResultError("upsert_document failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(result)), nil
}

func init() { Register(UpsertDocumentHandler{}) }
