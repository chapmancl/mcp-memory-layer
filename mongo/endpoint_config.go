package mongo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ParameterDef describes one parameter of a tool as stored in the MongoDB endpoint document.
// Fields mirror the mcp_config.mcp_tools JSON format exactly.
type ParameterDef struct {
	// PythonType is the type string from the config JSON (e.g. "str", "int", "List").
	PythonType string `bson:"type" json:"type"`
	// JSONType overrides PythonType when the Python string is ambiguous (e.g. "string", "array").
	JSONType string `bson:"json_type" json:"json_type"`

	Description     string   `bson:"description" json:"description"`
	Default         any      `bson:"default" json:"default"`
	Constraints     string   `bson:"constraints" json:"constraints"`           // e.g. "ge=1, le=50"
	FixedValue      string   `bson:"value" json:"value"`                       // informational hint
	SupportedFields []string `bson:"supported_fields" json:"supported_fields"` // appended to description
	ExampleUsage    []string `bson:"example_usage" json:"example_usage"`       // appended to description
	// ItemType is the JSON Schema type for array items ("string", "object", "number", "boolean").
	// Defaults to "string" when the param type is list/array and ItemType is omitted.
	ItemType        string   `bson:"item_type" json:"item_type"`
}

// ToolDef describes one tool entry within an endpoint document.
// ToolName is set from the map key during loading (not stored in the document itself).
type ToolDef struct {
	// ToolName is the MCP tool name exposed to the LLM. Set from the tools map key at load time.
	ToolName string `bson:"-" json:"-"`

	// Database is the MongoDB database for this tool. Copied from ModuleInfo.Database at load time.
	Database string `bson:"-" json:"-"`

	// HandlerType is the Go handler implementation to use. Defaults to ToolName if absent.
	HandlerType string `bson:"handler" json:"handler"`

	// ScopeRequired is the JWT scope needed to call this tool ("" = open, "write" = write scope).
	ScopeRequired string `bson:"scope_required" json:"scope_required"`

	Description string            `bson:"description" json:"description"`
	Required    []string          `bson:"required" json:"required"`
	Parameters  map[string]ParameterDef `bson:"parameters" json:"parameters"`
	Returns     string            `bson:"returns" json:"returns"`

	// Index is the Atlas search index name. Required for vector_search and text_search.
	Index string `bson:"index" json:"index"`

	// LocationField is the GeoJSON field path. Required for geospatial_search.
	LocationField string `bson:"location_field" json:"location_field"`

	// Collection pins this tool to a specific MongoDB collection.
	// When set:  collection param is excluded from the MCP schema; handler uses this value.
	// When "":   collection is a required call argument from the LLM.
	Collection string `bson:"collection" json:"collection"`

	// Projection is the MongoDB field projection applied to query results.
	Projection map[string]int `bson:"projection" json:"projection"`

	// Pipeline is a pre-defined aggregation pipeline for aggregate_query.
	// Stages may contain {{param_name}} placeholders for template substitution.
	// When set: pipeline param is excluded from the MCP schema.
	Pipeline []bson.Raw `bson:"pipeline" json:"-"`

	// Filter is a pre-defined filter document for upsert_document.
	// May contain {{param_name}} placeholders.
	// When set: filter param is excluded from the MCP schema.
	Filter bson.Raw `bson:"filter" json:"-"`

	// Update is a pre-defined update document for upsert_document.
	// May contain {{param_name}} placeholders.
	// When set: update param is excluded from the MCP schema.
	Update bson.Raw `bson:"update" json:"-"`
}

// ResolvedHandlerType returns HandlerType if set, otherwise ToolName.
func (t *ToolDef) ResolvedHandlerType() string {
	if t.HandlerType != "" {
		return t.HandlerType
	}
	return t.ToolName
}

// IsPinned returns true if this tool is pinned to a specific collection.
func (t *ToolDef) IsPinned() bool {
	return t.Collection != ""
}

// ModuleInfo holds the endpoint-level MongoDB connection context.
// collection is intentionally absent — collection is determined per tool, not per endpoint.
type ModuleInfo struct {
	Title       string `bson:"title" json:"title"`
	Description string `bson:"description" json:"description"`
	Database    string `bson:"database" json:"database"`
	URL         string `bson:"url" json:"url"`
	AgentPrompt string `bson:"agent_prompt" json:"agent_prompt"`
}

// EndpointConfig is the fully-loaded representation of one mcp_config.mcp_tools document.
// Tools is the flattened slice of ToolDef entries (map key → ToolName).
type EndpointConfig struct {
	Name       string     `bson:"Name"`
	ModuleInfo ModuleInfo `bson:"module_info"`
	Tools      []ToolDef  // populated from tools map during LoadEndpointConfig
	Active     bool       `bson:"active"`
}

// rawEndpointDoc is used only for BSON unmarshalling. The tools map requires
// special handling because each key becomes the ToolName.
type rawEndpointDoc struct {
	Name       string             `bson:"Name" json:"Name"`
	ModuleInfo ModuleInfo         `bson:"module_info" json:"module_info"`
	ToolsMap   map[string]ToolDef `bson:"tools" json:"tools"`
	Active     bool               `bson:"active" json:"active"`
}

// LoadEndpointConfig queries mcp_config.mcp_tools for the document matching endpointName,
// flattens the tools map into EndpointConfig.Tools (setting ToolName = map key),
// and resolves HandlerType defaults.
func LoadEndpointConfig(ctx context.Context, mc *MongoClient, endpointName string) (*EndpointConfig, error) {
	coll := mc.client.Database("mcp_config").Collection("mcp_tools")

	result := coll.FindOne(ctx, bson.M{"Name": endpointName})
	if result.Err() != nil {
		return nil, fmt.Errorf("LoadEndpointConfig: endpoint %q not found: %w", endpointName, result.Err())
	}

	var raw rawEndpointDoc
	if err := result.Decode(&raw); err != nil {
		return nil, fmt.Errorf("LoadEndpointConfig: decode failed: %w", err)
	}

	cfg := &EndpointConfig{
		Name:       raw.Name,
		ModuleInfo: raw.ModuleInfo,
		Active:     raw.Active,
		Tools:      make([]ToolDef, 0, len(raw.ToolsMap)),
	}

	for toolName, def := range raw.ToolsMap {
		def.ToolName = toolName
		def.Database = raw.ModuleInfo.Database
		// HandlerType defaults to the map key (tool name) if not explicitly set.
		if def.HandlerType == "" {
			def.HandlerType = toolName
		}
		cfg.Tools = append(cfg.Tools, def)
	}

	return cfg, nil
}

// LoadEndpointConfigFromFile reads an endpoint config from a local JSON file
// (same schema as the MongoDB document). Used to always load the memory
// endpoint alongside any primary endpoint.
func LoadEndpointConfigFromFile(path string) (*EndpointConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("LoadEndpointConfigFromFile: read %q: %w", path, err)
	}

	var raw rawEndpointDoc
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("LoadEndpointConfigFromFile: decode %q: %w", path, err)
	}

	cfg := &EndpointConfig{
		Name:       raw.Name,
		ModuleInfo: raw.ModuleInfo,
		Active:     raw.Active,
		Tools:      make([]ToolDef, 0, len(raw.ToolsMap)),
	}

	for toolName, def := range raw.ToolsMap {
		def.ToolName = toolName
		def.Database = raw.ModuleInfo.Database
		if def.HandlerType == "" {
			def.HandlerType = toolName
		}
		cfg.Tools = append(cfg.Tools, def)
	}

	return cfg, nil
}

// GetActiveEndpointNames returns the Name field of all active endpoint documents.
// Used by the discovery route (GET /).
func GetActiveEndpointNames(ctx context.Context, mc *MongoClient) ([]string, error) {
	coll := mc.client.Database("mcp_config").Collection("mcp_tools")

	cursor, err := coll.Find(ctx, bson.M{"active": true})
	if err != nil {
		return nil, fmt.Errorf("GetActiveEndpointNames: %w", err)
	}
	defer cursor.Close(ctx)

	var names []string
	for cursor.Next(ctx) {
		var doc struct {
			Name string `bson:"Name"`
		}
		if err := cursor.Decode(&doc); err != nil {
			continue
		}
		names = append(names, doc.Name)
	}
	return names, cursor.Err()
}
