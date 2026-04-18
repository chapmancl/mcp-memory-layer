package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"

	"gomcp/auth"
	"gomcp/mongo"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// ---------------------------------------------------------------------------
// ToolHandler interface — every handler type must implement this.
// ---------------------------------------------------------------------------

// ToolHandler is the contract for all tool handler implementations.
// Embed BaseHandler in each concrete struct to get default implementations.
type ToolHandler interface {
	// HandlerType returns the unique string key used in the MongoDB config
	// (e.g. "vector_search"). Must match the "handler" field in the tool entry.
	HandlerType() string

	// ValidateToolDef is called at BuildMCPTools time.
	// Return a non-nil error to skip this tool (error is logged; other tools continue).
	ValidateToolDef(tool mongo.ToolDef) error

	// BuildSchema returns the mcp.ToolOption slice that defines this tool's
	// MCP input schema. The default implementation in BaseHandler calls
	// buildSchemaFromToolDef() which handles all standard ParameterDef fields.
	// Override only when a handler needs params that can't be expressed in config.
	BuildSchema(tool mongo.ToolDef) []mcp.ToolOption

	// Handle executes the tool call. Called by mcp-go for each tools/call request.
	Handle(
		ctx context.Context,
		tool mongo.ToolDef,
		mc *mongo.MongoClient,
		req mcp.CallToolRequest,
	) (*mcp.CallToolResult, error)
}

// ---------------------------------------------------------------------------
// BaseHandler — embed this in every concrete handler.
// ---------------------------------------------------------------------------

// BaseHandler provides default no-op or generic implementations for all
// ToolHandler methods except HandlerType() and Handle(), which every concrete
// handler must implement.
type BaseHandler struct{}

// ValidateToolDef default: no required fields, always succeeds.
func (b BaseHandler) ValidateToolDef(mongo.ToolDef) error { return nil }

// BuildSchema default: delegates to the generic schema builder.
func (b BaseHandler) BuildSchema(tool mongo.ToolDef) []mcp.ToolOption {
	return buildSchemaFromToolDef(tool)
}

// ApplyTemplate replaces {{key}} placeholders in a bson.Raw document with
// values from args. Marshal → string replace → unmarshal.
// Available to all handlers via embedding.
func (b BaseHandler) ApplyTemplate(doc bson.Raw, args map[string]any) (bson.Raw, error) {
	if len(doc) == 0 {
		return doc, nil
	}
	s, err := bson.MarshalExtJSON(doc, true, false)
	if err != nil {
		return nil, fmt.Errorf("ApplyTemplate marshal: %w", err)
	}
	str := string(s)
	for k, v := range args {
		placeholder := "{{" + k + "}}"
		var replacement string
		switch val := v.(type) {
		case string:
			replacement = val
		default:
			b, _ := json.Marshal(v)
			replacement = string(b)
		}
		str = strings.ReplaceAll(str, placeholder, replacement)
	}
	var raw bson.Raw
	if err := bson.UnmarshalExtJSON([]byte(str), true, &raw); err != nil {
		return nil, fmt.Errorf("ApplyTemplate unmarshal: %w", err)
	}
	return raw, nil
}

// ApplyTemplateToStages applies ApplyTemplate to each stage in a pipeline slice.
func (b BaseHandler) ApplyTemplateToStages(stages []bson.Raw, args map[string]any) ([]bson.Raw, error) {
	result := make([]bson.Raw, len(stages))
	for i, stage := range stages {
		s, err := b.ApplyTemplate(stage, args)
		if err != nil {
			return nil, fmt.Errorf("stage %d: %w", i, err)
		}
		result[i] = s
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// Registry
// ---------------------------------------------------------------------------

// registry maps handler type name → ToolHandler implementation.
// Populated by each handler file's init() via Register().
var registry = map[string]ToolHandler{}

// Register adds a ToolHandler to the registry keyed by h.HandlerType().
// Called from init() in each handler file.
func Register(h ToolHandler) {
	key := h.HandlerType()
	if _, exists := registry[key]; exists {
		panic(fmt.Sprintf("tools: duplicate handler registration for %q", key))
	}
	registry[key] = h
}

// ---------------------------------------------------------------------------
// BuildMCPTools — called at startup and on /reset
// ---------------------------------------------------------------------------

// BuildMCPTools iterates EndpointConfig.Tools, resolves each handler, validates
// the ToolDef, generates the MCP schema, and wraps the handler function.
// Tools that fail validation are skipped (logged). Returns a slice ready for
// mcpServer.SetTools().
//
// toolMC is the data client connected to the endpoint's cluster (may be the
// same object as configMC when the endpoint lives on the mcp_config cluster).
func BuildMCPTools(cfg *mongo.EndpointConfig, toolMC *mongo.MongoClient) []server.ServerTool {
	var result []server.ServerTool

	for _, toolDef := range cfg.Tools {
		def := toolDef // capture for closure

		handlerType := def.ResolvedHandlerType()
		h, ok := registry[handlerType]
		if !ok {
			log.Printf("[tools] skipping %q: no handler registered for type %q", def.ToolName, handlerType)
			continue
		}

		if err := h.ValidateToolDef(def); err != nil {
			log.Printf("[tools] skipping %q: validation failed: %v", def.ToolName, err)
			continue
		}

		schemaOpts := h.BuildSchema(def)
		tool := mcp.NewTool(def.ToolName, schemaOpts...)

		handlerFn := buildHandlerFunc(h, def, toolMC)

		result = append(result, server.ServerTool{
			Tool:    tool,
			Handler: handlerFn,
		})

		log.Printf("[tools] registered %q (handler: %q, pinned: %v)", def.ToolName, handlerType, def.IsPinned())
	}

	return result
}

// buildHandlerFunc wraps a ToolHandler.Handle call as a server.ToolHandlerFunc,
// applying scope checks when ScopeRequired is set.
func buildHandlerFunc(h ToolHandler, def mongo.ToolDef, toolMC *mongo.MongoClient) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		// Scope check — enforced here so individual handlers don't need to.
		if def.ScopeRequired != "" {
			tok := auth.TokenFromContext(ctx)
			if !tok.HasScope(def.ScopeRequired) {
				return mcp.NewToolResultError(fmt.Sprintf(
					"insufficient scope: %q required", def.ScopeRequired,
				)), nil
			}
		}
		return h.Handle(ctx, def, toolMC, req)
	}
}

// ---------------------------------------------------------------------------
// Generic schema builder
// ---------------------------------------------------------------------------

// buildSchemaFromToolDef generates mcp.ToolOption entries from a ToolDef's
// Parameters map, applying collection/pipeline/filter/update pinning rules.
func buildSchemaFromToolDef(tool mongo.ToolDef) []mcp.ToolOption {
	opts := []mcp.ToolOption{
		mcp.WithDescription(tool.Description),
	}

	// Build the set of parameter names that are pinned by config and must be
	// excluded from the MCP schema entirely.
	skipParams := map[string]bool{}
	if tool.Collection != ""    { skipParams["collection"] = true }
	if tool.Pipeline != nil     { skipParams["pipeline"] = true }
	if len(tool.Filter) > 0    { skipParams["filter"] = true }
	if len(tool.Update) > 0    { skipParams["update"] = true }

	// Build required set for fast lookup, excluding pinned params.
	requiredSet := map[string]bool{}
	for _, r := range tool.Required {
		if !skipParams[r] {
			requiredSet[r] = true
		}
	}

	for paramName, def := range tool.Parameters {
		if skipParams[paramName] {
			continue
		}

		propOpts := buildPropertyOptions(paramName, def, requiredSet[paramName])
		withFn := mapPythonType(paramName, def)
		if withFn == nil {
			log.Printf("[schema] unknown type %q for param %q in tool %q — skipping", def.PythonType, paramName, tool.ToolName)
			continue
		}
		opts = append(opts, withFn(propOpts...))
	}

	return opts
}

// buildPropertyOptions assembles mcp.PropertyOption values for a single parameter.
func buildPropertyOptions(name string, def mongo.ParameterDef, required bool) []mcp.PropertyOption {
	var propOpts []mcp.PropertyOption

	// Build description: base + supported_fields + example_usage.
	desc := def.Description
	if len(def.SupportedFields) > 0 {
		desc += "\nSupported fields: " + strings.Join(def.SupportedFields, ", ")
	}
	if len(def.ExampleUsage) > 0 {
		desc += "\nExamples: " + strings.Join(def.ExampleUsage, "; ")
	}
	if desc != "" {
		propOpts = append(propOpts, mcp.Description(desc))
	}

	if required {
		propOpts = append(propOpts, mcp.Required())
	}

	if def.Default != nil {
		switch v := def.Default.(type) {
		case string:
			propOpts = append(propOpts, mcp.DefaultString(v))
		case bool:
			propOpts = append(propOpts, mcp.DefaultBool(v))
		case float64:
			propOpts = append(propOpts, mcp.DefaultNumber(v))
		case int:
			propOpts = append(propOpts, mcp.DefaultNumber(float64(v)))
		case int64:
			propOpts = append(propOpts, mcp.DefaultNumber(float64(v)))
		case []any:
			propOpts = append(propOpts, mcp.DefaultArray(v))
		case []string:
			propOpts = append(propOpts, mcp.DefaultArray(v))
		}
	}

	// Parse constraints: "ge=1, le=50" → Min/Max.
	propOpts = append(propOpts, parseConstraints(def.Constraints)...)

	return propOpts
}

// mapPythonType maps a Python type string (or json_type override) to the
// corresponding mcp.With* constructor function.
// Returns nil if the type is unrecognised.
func mapPythonType(name string, def mongo.ParameterDef) func(...mcp.PropertyOption) mcp.ToolOption {
	// json_type override takes precedence.
	typStr := def.JSONType
	if typStr == "" {
		typStr = def.PythonType
	}
	typStr = strings.ToLower(strings.TrimSpace(typStr))

	// Strip Optional[...] wrapper.
	if strings.HasPrefix(typStr, "optional[") {
		typStr = strings.TrimSuffix(strings.TrimPrefix(typStr, "optional["), "]")
	}

	switch typStr {
	case "str", "string":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithString(name, opts...)
		}
	case "int", "integer":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithNumber(name, opts...)
		}
	case "float", "number":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithNumber(name, opts...)
		}
	case "bool", "boolean":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithBoolean(name, opts...)
		}
	case "list", "array":
		itemType := def.ItemType
		if itemType == "" {
			itemType = "string"
		}
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			var itemOpt mcp.PropertyOption
			switch itemType {
			case "object":
				itemOpt = mcp.Items(map[string]any{"type": "object"})
			case "number", "integer":
				itemOpt = mcp.WithNumberItems()
			case "boolean":
				itemOpt = mcp.WithBooleanItems()
			default:
				itemOpt = mcp.WithStringItems()
			}
			return mcp.WithArray(name, append(opts, itemOpt)...)
		}
	case "list[dict[str, any]]", "list[dict]":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithArray(name, append(opts, mcp.Items(map[string]any{"type": "object"}))...)
		}
	case "dict", "object":
		return func(opts ...mcp.PropertyOption) mcp.ToolOption {
			return mcp.WithObject(name, opts...)
		}
	default:
		// Unrecognised — log handled by caller.
		return nil
	}
}

// parseConstraints parses a constraints string like "ge=1, le=50" into
// mcp.PropertyOption values.
func parseConstraints(s string) []mcp.PropertyOption {
	if s == "" {
		return nil
	}
	var opts []mcp.PropertyOption
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		val, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
		if err != nil {
			continue
		}
		switch key {
		case "ge":
			opts = append(opts, mcp.Min(val))
		case "le":
			opts = append(opts, mcp.Max(val))
		case "gt":
			opts = append(opts, mcp.Min(val)) // approximate; MCP uses inclusive
		case "lt":
			opts = append(opts, mcp.Max(val))
		}
	}
	return opts
}

// ---------------------------------------------------------------------------
// Result helpers
// ---------------------------------------------------------------------------

// ResultToJSON marshals a value to a JSON string for use in mcp.NewToolResultText.
func ResultToJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf(`{"error":"failed to serialize result: %s"}`, err)
	}
	return string(b)
}
