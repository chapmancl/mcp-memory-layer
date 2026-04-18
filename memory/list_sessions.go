package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryListSessionsHandler is a thin MCP adapter over memservice.ListSessions.
type MemoryListSessionsHandler struct{ tools.BaseHandler }

func (h MemoryListSessionsHandler) HandlerType() string { return "memory_list_sessions" }

func (h MemoryListSessionsHandler) Handle(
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

	svcReq := memservice.ListSessionsRequest{
		AgentID:  agentID,
		Username: resolveUsername(req.GetString("username", ""), tok),
		Limit:    req.GetInt("limit", 10),
	}

	result, err := memservice.ListSessions(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
}

func init() { tools.Register(MemoryListSessionsHandler{}) }
