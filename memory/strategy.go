package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryStrategyStoreHandler is a thin MCP adapter over memservice.StrategyStore.
type MemoryStrategyStoreHandler struct{ tools.BaseHandler }

func (h MemoryStrategyStoreHandler) HandlerType() string { return "memory_strategy_store" }

func (h MemoryStrategyStoreHandler) Handle(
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

	name, err := req.RequireString("name")
	if err != nil {
		return mcp.NewToolResultError("name is required: " + err.Error()), nil
	}
	description, err := req.RequireString("description")
	if err != nil {
		return mcp.NewToolResultError("description is required: " + err.Error()), nil
	}

	args := req.GetArguments()
	svcReq := memservice.StrategyStoreRequest{
		AgentID:              agentID,
		Name:                 name,
		Description:          description,
		Tags:                 extractStringList(args, "tags"),
		ShardKeys:            extractStringList(args, "shard_keys"),
		MetadataRequirements: extractStringList(args, "metadata_requirements"),
		PipelineTemplate:     extractDict(args, "pipeline_template"),
		FilterTemplate:       extractDict(args, "filter_template"),
	}

	result, err := memservice.StrategyStore(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	return mcp.NewToolResultText(tools.ResultToJSON(map[string]any{
		"id":         result.ID,
		"name":       result.Name,
		"shard_keys": result.ShardKeys,
		"tags":       result.Tags,
		"action":     result.Action,
	})), nil
}

// MemoryStrategyRecallHandler is a thin MCP adapter over memservice.StrategyRecall.
type MemoryStrategyRecallHandler struct{ tools.BaseHandler }

func (h MemoryStrategyRecallHandler) HandlerType() string { return "memory_strategy_recall" }

func (h MemoryStrategyRecallHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	query := req.GetString("query", "")

	svcReq := memservice.StrategyRecallRequest{
		Name:  req.GetString("name", ""),
		Query: query,
		Limit: req.GetInt("limit", 3),
		Tags:  extractStringList(req.GetArguments(), "tags"),
	}

	result, err := memservice.StrategyRecall(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	return mcp.NewToolResultText(tools.ResultToJSON(map[string]any{
		"strategies": result.Strategies,
		"count":      result.Count,
		"query":      result.Query,
	})), nil
}

func init() {
	tools.Register(MemoryStrategyStoreHandler{})
	tools.Register(MemoryStrategyRecallHandler{})
}
