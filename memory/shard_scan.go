package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryShardScanHandler is a thin MCP adapter over memservice.ShardScan and memservice.ShardList.
// operation=scan (default): vector similarity search over a shard — requires query.
// operation=list: return shard members in insertion order — no query needed.
type MemoryShardScanHandler struct{ tools.BaseHandler }

func (h MemoryShardScanHandler) HandlerType() string { return "memory_shard_scan" }

func (h MemoryShardScanHandler) Handle(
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

	memoryType, err := req.RequireString("memory_type")
	if err != nil {
		return mcp.NewToolResultError("memory_type is required: " + err.Error()), nil
	}
	shardKey := memoryType + "|" + agentID

	operation := req.GetString("operation", "scan")

	if operation == "list" {
		svcReq := memservice.ShardListRequest{
			ShardKey: shardKey,
			Limit:    req.GetInt("limit", 50),
			Offset:   req.GetInt("offset", 0),
		}
		result, err := memservice.ShardList(ctx, mc, tool.Database, svcReq)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
	}

	// Default: scan (vector similarity)
	query, err := req.RequireString("query")
	if err != nil {
		return mcp.NewToolResultError("query is required for operation=scan: " + err.Error()), nil
	}
	svcReq := memservice.ShardScanRequest{
		Query:           query,
		ShardKey:        shardKey,
		Limit:           req.GetInt("limit", 10),
		RerankWithAtlas: req.GetBool("rerank_with_atlas", false),
	}

	result, err := memservice.ShardScan(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
}

func init() { tools.Register(MemoryShardScanHandler{}) }
