package memory

import (
	"context"

	"gomcp/auth"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

// MemoryIntakeHandler is a thin MCP adapter over memservice.Intake.
type MemoryIntakeHandler struct{ tools.BaseHandler }

func (h MemoryIntakeHandler) HandlerType() string { return "memory_intake" }

func (h MemoryIntakeHandler) Handle(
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

	content, err := req.RequireString("content")
	if err != nil {
		return mcp.NewToolResultError("content is required: " + err.Error()), nil
	}

	args := req.GetArguments()

	// Memories are shared by default (is_isolated absent/false).
	// Agents with the memory:isolate scope have all their memories forced to
	// isolated, regardless of what the caller passes. Otherwise the caller
	// may explicitly pass is_isolated=true to isolate a single memory.
	isIsolated := req.GetBool("is_isolated", false)
	if tok.HasScope("memory:isolate") {
		isIsolated = true
	}

	svcReq := memservice.IntakeRequest{
		Content:       content,
		AgentID:       agentID,
		Username:      resolveUsername(req.GetString("username", ""), tok),
		SessionID:     req.GetString("session_id", ""),
		MemoryType:    req.GetString("memory_type", "general"),
		Importance:    req.GetFloat("importance", 0.5),
		DecayRate:     req.GetFloat("decay_rate", 0.01),
		SchemaVersion: req.GetString("schema_version", ""),
		IsIsolated:    isIsolated,
		Tags:          extractStringList(args, "tags"),
		Entities:      extractStringList(args, "entities"),
		RelatedDocs:   extractRelatedDocs(args, "related_docs"),
		Sources:       extractStringList(args, "sources"),
		Payload:       extractDict(args, "payload"),
	}

	result, err := memservice.Intake(ctx, mc, tool.Database, svcReq)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(tools.ResultToJSON(result)), nil
}

func init() { tools.Register(MemoryIntakeHandler{}) }
