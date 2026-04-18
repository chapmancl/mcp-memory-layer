//go:build !memonly

package tools

import (
	"context"

	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// GetCollectionInfoHandler returns schema and sample documents from a collection.
// Collection may be pinned in config or passed by the caller.
type GetCollectionInfoHandler struct{ BaseHandler }

func (h GetCollectionInfoHandler) HandlerType() string { return "get_collection_info" }

func (h GetCollectionInfoHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	collection := tool.Collection
	if collection == "" {
		if c, err := req.RequireString("collection"); err == nil {
			collection = c
		}
	}

	// If a specific collection was identified, return info for just that one.
	if collection != "" {
		info, err := mc.GetCollectionInfo(ctx, tool.Database, collection)
		if err != nil {
			return mcp.NewToolResultError("get_collection_info failed: " + err.Error()), nil
		}

		result := bson.M{
			"mongodb": bson.M{
				"database": tool.Database,
				"collections": bson.M{
					collection: info,
				},
			},
		}
		return mcp.NewToolResultText(ResultToJSON(result)), nil
	}

	// No collection specified — return info for all collections in the database.
	names, err := mc.ListCollectionNames(ctx, tool.Database)
	if err != nil {
		return mcp.NewToolResultError("list collections failed: " + err.Error()), nil
	}

	collections := bson.M{}
	for _, name := range names {
		info, err := mc.GetCollectionInfo(ctx, tool.Database, name)
		if err != nil {
			collections[name] = bson.M{"error": err.Error()}
			continue
		}
		collections[name] = info
	}

	result := bson.M{
		"mongodb": bson.M{
			"database":    tool.Database,
			"collections": collections,
		},
	}
	return mcp.NewToolResultText(ResultToJSON(result)), nil
}

func init() { Register(GetCollectionInfoHandler{}) }
