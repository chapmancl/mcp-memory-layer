package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryReflectHandler is a thin MCP adapter over memservice.Reflect.
type MemoryReflectHandler struct{ tools.BaseHandler }

func (h MemoryReflectHandler) HandlerType() string { return "memory_reflect" }

func (h MemoryReflectHandler) Handle(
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

	operation, err := req.RequireString("operation")
	if err != nil {
		return mcp.NewToolResultError("operation is required: " + err.Error()), nil
	}

	args := req.GetArguments()
	memoryType := req.GetString("memory_type", "general")
	svcReq := memservice.ReflectRequest{
		AgentID:      agentID,
		Username:     resolveUsername(req.GetString("username", ""), tok),
		Operation:    operation,
		MemoryIDs:    extractStringList(args, "memory_ids"),
		NewTags:      extractStringList(args, "new_tags"),
		ExpiresAt:    req.GetString("expires_at", ""),
		Importance:   req.GetFloat("importance", 0.5),
		DecayRate:    req.GetFloat("decay_rate", -1),
		MergeContent: req.GetString("merge_content", ""),
		MergePayload: extractDict(args, "merge_payload"),
		PatchPayload: extractDict(args, "patch_payload"),
		MemoryType:   memoryType,
		ShardKey:     memoryType + "|" + agentID,
		KeepSession:  req.GetBool("keep_session", false),
	}

	result, err := memservice.Reflect(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	out := map[string]any{"operation": result.Operation}
	for k, v := range result.Data {
		out[k] = v
	}
	return mcp.NewToolResultText(tools.ResultToJSON(out)), nil
}

func init() { tools.Register(MemoryReflectHandler{}) }
