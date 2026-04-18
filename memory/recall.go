package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryRecallHandler is a thin MCP adapter over memservice.Recall.
type MemoryRecallHandler struct{ tools.BaseHandler }

func (h MemoryRecallHandler) HandlerType() string { return "memory_recall" }

func (h MemoryRecallHandler) Handle(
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

	query, err := req.RequireString("query")
	if err != nil {
		return mcp.NewToolResultError("query is required: " + err.Error()), nil
	}

	args := req.GetArguments()

	svcReq := memservice.RecallRequest{
		Query:               query,
		AgentID:             agentID,
		Username:            resolveUsername(req.GetString("username", ""), tok),
		SessionID:           req.GetString("session_id", ""),
		Scope:               req.GetString("scope", "all"),
		Limit:               req.GetInt("limit", 10),
		NumCandidates:       req.GetInt("num_candidates", 150),
		ImportanceThreshold: req.GetFloat("importance_threshold", 0.0),
		StrategyID:          req.GetString("strategy_id", ""),
		MemoryTypes:         extractStringList(args, "memory_types"),
		Tags:                extractStringList(args, "tags"),
		Entities:            extractStringList(args, "entities"),
	}

	result, err := memservice.Recall(ctx, mc, tool.Database, svcReq, tool.Projection)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
}

func init() { tools.Register(MemoryRecallHandler{}) }
