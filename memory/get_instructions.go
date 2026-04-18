package memory

import (
	"context"
	"os"

	"gomcp/mongo"
	"gomcp/tools"

	"github.com/mark3labs/mcp-go/mcp"
)

const instructionsFile = "configs/memory_instructions.md"

// MemoryGetInstructionsHandler returns the full agent operating instructions
// from configs/memory_instructions.md. Falls back to tool.Description if the
// file cannot be read (e.g. during local dev without the file present).
type MemoryGetInstructionsHandler struct{ tools.BaseHandler }

func (h MemoryGetInstructionsHandler) HandlerType() string { return "memory_get_instructions" }

func (h MemoryGetInstructionsHandler) Handle(
	ctx context.Context,
	tool mongo.ToolDef,
	mc *mongo.MongoClient,
	req mcp.CallToolRequest,
) (*mcp.CallToolResult, error) {
	data, err := os.ReadFile(instructionsFile)
	if err != nil {
		// Graceful fallback: return the description baked into the tool def.
		return mcp.NewToolResultText(tool.Description), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

func init() { tools.Register(MemoryGetInstructionsHandler{}) }
