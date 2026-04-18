package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryQueryHandler is a thin MCP adapter over memservice.Query.
// It provides deterministic field-based lookup without requiring an embedding —
// use this when you know IDs directly or need to filter by exact field values
// (e.g. payload.status = "pending").
type MemoryQueryHandler struct{ tools.BaseHandler }

func (h MemoryQueryHandler) HandlerType() string { return "memory_query" }

func (h MemoryQueryHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	tok := auth.TokenFromContext(ctx)
	if tok == nil || tok.ClientID == "" {
		return mcp.NewToolResultError("agent_id could not be resolved from auth token"), nil
	}
	agentID := tok.ClientID

	args := req.GetArguments()
	svcReq := memservice.QueryRequest{
		AgentID:  agentID,
		Username: req.GetString("username", ""), // not auto-resolved — only filter if explicitly provided
		IDs:      extractStringList(args, "ids"),
		Filter:   extractDict(args, "filter"),
		Scope:    req.GetString("scope", "all"),
		SortBy:   req.GetString("sort_by", "created_at"),
		SortDir:  req.GetString("sort_dir", "desc"),
		Limit:    req.GetInt("limit", 20),
	}

	result, err := memservice.Query(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
}

func init() { tools.Register(MemoryQueryHandler{}) }
