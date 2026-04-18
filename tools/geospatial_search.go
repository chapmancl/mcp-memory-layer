//go:build !memonly

package tools

import (
	"context"
	"fmt"

	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
)

// GeospatialSearchHandler performs a $geoNear aggregation query.
// Requires: LocationField and Collection in ToolDef.
type GeospatialSearchHandler struct{ BaseHandler }

func (h GeospatialSearchHandler) HandlerType() string { return "geospatial_search" }

func (h GeospatialSearchHandler) ValidateToolDef(tool mongo.ToolDef) error {
	if tool.LocationField == "" {
		return fmt.Errorf("geospatial_search requires 'location_field' in config")
	}
	if tool.Collection == "" {
		return fmt.Errorf("geospatial_search requires 'collection' in config")
	}
	return nil
}

func (h GeospatialSearchHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	lon, err := req.RequireFloat("longitude")
	if err != nil {
		return mcp.NewToolResultError("longitude is required: " + err.Error()), nil
	}
	lat, err := req.RequireFloat("latitude")
	if err != nil {
		return mcp.NewToolResultError("latitude is required: " + err.Error()), nil
	}

	maxDist := req.GetFloat("max_distance", 5000.0)
	minDist := req.GetFloat("min_distance", 0.0)
	limit := req.GetInt("limit", 10)

	var filters any
	if v, ok := req.GetArguments()["filters"]; ok {
		filters = v
	}

	results, err := mc.GeospatialSearch(ctx,
		tool.Database, tool.Collection, tool.LocationField,
		lon, lat, &maxDist, &minDist, filters, limit, tool.Projection,
	)
	if err != nil {
		return mcp.NewToolResultError("geospatial_search failed: " + err.Error()), nil
	}

	return mcp.NewToolResultText(ResultToJSON(map[string]any{
		"results": results,
		"count":   len(results),
		"query_info": map[string]any{
			"longitude":    lon,
			"latitude":     lat,
			"max_distance": maxDist,
			"min_distance": minDist,
			"limit":        limit,
		},
	})), nil
}

func init() { Register(GeospatialSearchHandler{}) }
