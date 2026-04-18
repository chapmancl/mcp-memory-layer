package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemorySchemaHandler is a thin MCP adapter over memservice.SchemaDeclare.
type MemorySchemaHandler struct{ tools.BaseHandler }

func (h MemorySchemaHandler) HandlerType() string { return "memory_schema_declare" }

func (h MemorySchemaHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	tok := auth.TokenFromContext(ctx)
	if tok == nil || tok.ClientID == "" {
		return mcp.NewToolResultError("agent_id could not be resolved from auth token"), nil
	}

	typeName, err := req.RequireString("type_name")
	if err != nil {
		return mcp.NewToolResultError("type_name is required: " + err.Error()), nil
	}

	svcReq := memservice.SchemaRequest{
		AgentID:     tok.ClientID,
		TypeName:    typeName,
		Version:     req.GetString("version", "1.0"),
		Description: req.GetString("description", ""),
		Fields:      extractDict(req.GetArguments(), "fields"),
	}

	result, err := memservice.SchemaDeclare(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	return mcp.NewToolResultText(tools.ResultToJSON(map[string]any{
		"id":                result.ID,
		"type_name":         result.TypeName,
		"version":           result.Version,
		"action":            result.Action,
		"existing_versions": result.ExistingVersions,
	})), nil
}

func init() { tools.Register(MemorySchemaHandler{}) }
