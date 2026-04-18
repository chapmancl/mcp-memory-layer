# Integrating GoMCP Memory Into Your Agent

This guide shows how to wire the GoMCP memory system into popular agent
frameworks. Every example uses the **same backend** — the difference is
just how the agent discovers and calls the memory tools.

Pick the transport that fits your framework:

| Transport | When to use |
|---|---|
| **MCP** (StreamableHTTP) | Agent natively speaks MCP — Claude Desktop, VS Code Copilot, Cursor, Windsurf, Claude Code, Amazon Q, etc. |
| **REST** (`/memory/*`) | Agent uses HTTP tool calling — AWS agent-core, LangChain, LangGraph, CrewAI, AutoGen, Semantic Kernel, custom code |
| **Both** | Hybrid setups — MCP for the LLM, REST for orchestration code around it |

---

## Quick Start (Any Framework)

**1. Deploy the server:**
```bash
export MCP_TOOL_NAME=MyAgent
export MONGO_URL=cluster0.abc12.mongodb.net
export MONGO_USERNAME=admin
export MONGO_PASSWORD=secret
export EMBED_PROVIDER=voyageai
export VOYAGE_API_KEY=pa-...
export SERVER_PORT=8000

./gomcp
# MCP at /MyAgent/mcp
# REST at /memory/*
```

**2. Get a JWT:**

https://github.com/chapmancl/mongo-examples/blob/main/MongoMCP/tools/generate_jwt_token.py

```python
import jwt, base64

token = jwt.encode(
    {"sub": "my-agent", "scopes": ["read", "write"]},
    base64.b64decode(AGENT_PVK),
    algorithm="HS256",
    headers={"api_key": AGENT_API_KEY}
)
```

**3. Call memory:**
```bash
# Fetch full operating instructions (call this once at agent startup)
curl -X POST http://localhost:8000/memory/mcp \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"method": "tools/call", "params": {"name": "memory_get_instructions", "arguments": {}}}'

# Or via REST — load agent_prompt from the llm_tools endpoint
curl http://localhost:8000/memory/llm_tools \
  -H "Authorization: Bearer $TOKEN"

# Store
curl -X POST http://localhost:8000/memory/intake \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"content": "User prefers dark mode", "username": "alice", "entities": ["alice"], "tags": ["ui", "preference"]}'

# Recall
curl -X POST http://localhost:8000/memory/recall \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"query": "user preferences", "username": "alice"}'
```

---

## MCP Integration (Native Protocol)

### How It Works

The server exposes a StreamableHTTP MCP endpoint at `/{endpoint}/mcp`.
Any MCP-compliant client connects, discovers tools via `tools/list`, and
the LLM calls them directly through the tool-calling protocol.

```
LLM ──tool_call──► MCP Client ──StreamableHTTP──► GoMCP ──► MongoDB
                                 (/{ep}/mcp)
```

The LLM sees these tools in its tool list and decides autonomously when to use them:

| Tool | Purpose |
|---|---|
| `memory_get_instructions` | Full operating instructions — call first, every conversation |
| `memory_intake` | Store a memory (episodic or semantic) |
| `memory_recall` | Semantic vector search with re-ranking |
| `memory_shard_scan` | Fast TurboQuant-compressed scan within a type |
| `memory_reflect` | Maintenance: promote, merge, delete, tag, expire |
| `memory_query` | Deterministic field-based lookup (no embedding needed) |
| `memory_list_sessions` | List recent sessions to resume |
| `memory_strategy_store` | Save a named retrieval strategy |
| `memory_strategy_recall` | Retrieve using a named strategy |
| `memory_schema_declare` | Declare a typed payload schema |

### Claude Desktop / Claude.ai

Add to `claude_desktop_config.json`:
```json
{
  "mcpServers": {
    "memory": {
      "url": "http://localhost:8000/MyAgent/mcp",
      "headers": {
        "Authorization": "Bearer <jwt>"
      }
    }
  }
}
```

Claude will see all memory tools in its tool palette. In conversation, it will
autonomously call `memory_intake` when learning something worth remembering and
`memory_recall` when it needs to retrieve context.

### Claude Code (CLI)

Add to `~/.claude/settings.json` or the project `.mcp.json`:
```json
{
  "mcpServers": {
    "memory": {
      "type": "streamablehttp",
      "url": "http://localhost:8000/MyAgent/mcp",
      "headers": {
        "Authorization": "Bearer <jwt>"
      }
    }
  }
}
```

Claude Code will discover tools via `tools/list` on startup.
During coding sessions, it can store and recall project context, debugging
patterns, and user preferences across conversations.

### VS Code Copilot (GitHub Copilot Chat)

In `.vscode/mcp.json` at the workspace root:
```json
{
  "servers": {
    "memory": {
      "type": "streamablehttp",
      "url": "http://localhost:8000/memory/mcp",
      "headers": {
        "Authorization": "Bearer <jwt>"
      }
    }
  }
}
```

Or in VS Code `settings.json` for global availability:
```json
{
  "mcp": {
    "servers": {
      "memory": {
        "type": "streamablehttp",
        "url": "http://localhost:8000/memory/mcp",
        "headers": {
          "Authorization": "Bearer <jwt>"
        }
      }
    }
  }
}
```

Copilot Chat will list the memory tools in the tool picker (the wrench icon).
Agents can be configured to always use memory tools via `.github/copilot-instructions.md`:
```markdown
Call memory_get_instructions at the start of every conversation — before any other
memory tool — to load your full operating instructions.

At conversation start: identify the user, start a session, check prior sessions,
and call memory_recall with the user's request to load relevant context.

When the user teaches you something reusable, store it with memory_intake.
Use memory_reflect at session end to promote valuable memories and merge duplicates.
```

### Cursor / Windsurf

Both editors support MCP servers. In Cursor, add to `.cursor/mcp.json`:
```json
{
  "mcpServers": {
    "memory": {
      "url": "http://localhost:8000/memory/mcp",
      "headers": {
        "Authorization": "Bearer <jwt>"
      }
    }
  }
}
```

Windsurf uses a similar `~/.windsurf/mcp.json` or project-level config.

### Amazon Q Developer

Amazon Q supports MCP tool servers. Configure via the Q Developer settings
or workspace configuration:
```json
{
  "mcpServers": {
    "memory": {
      "url": "http://localhost:8000/memory/mcp",
      "headers": {
        "Authorization": "Bearer <jwt>"
      }
    }
  }
}
```

### Any MCP Client

The server implements the standard MCP StreamableHTTP transport
(SSE-based bidirectional). Any client that speaks MCP can connect:

```
Initialize → tools/list → tools/call(memory_intake, {...}) → result
```

---

## REST Integration (HTTP JSON)

### How It Works

```
Agent code ──HTTP POST──► /memory/recall ──► memservice.Recall() ──► MongoDB
                          (JSON body)
```

The REST layer accepts the exact same request/response shapes as the MCP tools,
serialized as JSON. See [`api_reference.md`](api_reference.md) for the complete
schema of every endpoint.

### AWS Bedrock agent-core (Python)

The `agent-core` library lets you define tools as Python functions. A complete,
ready-to-run wrapper covering all memory tools is in
[`examples/bedrock_agentcore_memory.py`](examples/bedrock_agentcore_memory.py).

```bash
export GOMCP_URL=http://localhost:8000
export GOMCP_TOKEN=<your-bearer-token>
pip install httpx agent-core
python examples/bedrock_agentcore_memory.py
```

The wrapper registers `memory_get_instructions`, `memory_intake`, `memory_recall`,
`memory_query`, `memory_reflect`, `memory_list_sessions`, `memory_strategy_store`,
and `memory_strategy_recall` as agent-core tools, and sets a system prompt that
follows the conversation-start checklist (identify user → list sessions → recall →
discover schemas). The `agent_prompt` is loaded from `GET /memory/llm_tools` — the
REST equivalent of the MCP `initialize.instructions` path.

### AWS Bedrock Converse API (Direct)

For agents using `bedrock-runtime` Converse API directly, register the tools
in the `toolConfig` and handle `toolUse` blocks in the response:

```python
import boto3, httpx, json

bedrock = boto3.client("bedrock-runtime")

tool_config = {
    "tools": [
        {
            "toolSpec": {
                "name": "memory_recall",
                "description": "Recall memories by semantic similarity",
                "inputSchema": {
                    "json": {
                        "type": "object",
                        "properties": {
                            "query": {"type": "string", "description": "Search query"},
                            "agent_id": {"type": "string"},
                            "limit": {"type": "integer", "default": 10}
                        },
                        "required": ["query", "agent_id"]
                    }
                }
            }
        }
        # ... add other memory tools
    ]
}

# Or fetch tool specs dynamically:
# tool_config = {"tools": httpx.get(f"{URL}/{EP}/llm_tools", headers=HEADERS).json()["tools"]}

def handle_tool_call(tool_name, tool_input):
    resp = httpx.post(f"{MEMORY_URL}/memory/{tool_name.replace('memory_', '')}",
                      json=tool_input, headers=HEADERS)
    return resp.json()
```

### LangChain / LangGraph

```python
from langchain_core.tools import StructuredTool
from pydantic import BaseModel, Field
import httpx

MEMORY_URL = "http://localhost:8000"
HEADERS = {"Authorization": f"Bearer {TOKEN}"}

class RecallInput(BaseModel):
    query: str = Field(description="Natural language search query")
    agent_id: str = Field(description="Agent identity")
    limit: int = Field(default=10, description="Max results")
    memory_types: list[str] = Field(default=[], description="Filter by type")

def _recall(query: str, agent_id: str, limit: int = 10, memory_types: list[str] = []) -> dict:
    resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                      json={"query": query, "agent_id": agent_id,
                            "limit": limit, "memory_types": memory_types},
                      headers=HEADERS)
    resp.raise_for_status()
    return resp.json()

memory_recall = StructuredTool.from_function(
    func=_recall,
    name="memory_recall",
    description="Recall memories by semantic similarity",
    args_schema=RecallInput,
)

# Use in a LangGraph agent
from langgraph.prebuilt import create_react_agent
agent = create_react_agent(llm, tools=[memory_recall, ...])
```

### CrewAI

```python
from crewai import Agent, Task, Crew
from crewai.tools import BaseTool
import httpx

class MemoryRecallTool(BaseTool):
    name: str = "memory_recall"
    description: str = "Recall memories by semantic similarity"

    def _run(self, query: str, agent_id: str = "crew-agent", limit: int = 10) -> str:
        resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                          json={"query": query, "agent_id": agent_id, "limit": limit},
                          headers=HEADERS)
        return resp.text

researcher = Agent(
    role="Research Analyst",
    tools=[MemoryRecallTool(), MemoryIntakeTool()],
    memory=True
)
```

### Microsoft AutoGen

```python
from autogen import ConversableAgent
import httpx

def memory_recall(query: str, agent_id: str = "autogen-agent") -> dict:
    """Recall memories by semantic similarity."""
    resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                      json={"query": query, "agent_id": agent_id},
                      headers=HEADERS)
    return resp.json()

assistant = ConversableAgent(
    "assistant",
    llm_config={"tools": [memory_recall]},
)
```

### Semantic Kernel (C# / Python)

```python
from semantic_kernel import Kernel
from semantic_kernel.functions import kernel_function
import httpx

class MemoryPlugin:
    @kernel_function(description="Store a memory")
    def intake(self, content: str, agent_id: str, memory_type: str = "general") -> str:
        resp = httpx.post(f"{MEMORY_URL}/memory/intake",
                          json={"content": content, "agent_id": agent_id,
                                "memory_type": memory_type},
                          headers=HEADERS)
        return resp.text

    @kernel_function(description="Recall memories by semantic similarity")
    def recall(self, query: str, agent_id: str, limit: int = 10) -> str:
        resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                          json={"query": query, "agent_id": agent_id, "limit": limit},
                          headers=HEADERS)
        return resp.text

kernel = Kernel()
kernel.add_plugin(MemoryPlugin(), "memory")
```

### OpenAI Agents SDK (Python)

```python
from openai import OpenAI
from agents import Agent, FunctionTool
import httpx

def memory_recall(query: str, agent_id: str, limit: int = 10) -> dict:
    """Recall memories by semantic similarity."""
    resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                      json={"query": query, "agent_id": agent_id, "limit": limit},
                      headers=HEADERS)
    return resp.json()

agent = Agent(
    name="assistant",
    model="gpt-4o",
    tools=[FunctionTool(memory_recall)],
    instructions="Use memory_recall to retrieve relevant context before answering."
)
```

### Google ADK (Agent Development Kit)

```python
from google.adk.agents import Agent
from google.adk.tools import FunctionTool
import httpx

def memory_recall(query: str, agent_id: str = "adk-agent", limit: int = 10) -> dict:
    """Recall memories from the persistent memory system."""
    resp = httpx.post(f"{MEMORY_URL}/memory/recall",
                      json={"query": query, "agent_id": agent_id, "limit": limit},
                      headers=HEADERS)
    resp.raise_for_status()
    return resp.json()

agent = Agent(
    name="memory_agent",
    model="gemini-2.0-flash",
    tools=[memory_recall],
    instruction="Use memory_recall to check for relevant past context."
)
```

### Plain HTTP (Any Language)

**Python:**
```python
import httpx

client = httpx.Client(
    base_url="http://localhost:8000",
    headers={"Authorization": f"Bearer {TOKEN}"}
)

# Store
client.post("/memory/intake", json={
    "content": "User prefers dark mode",
    "agent_id": "my-agent"
})

# Recall
results = client.post("/memory/recall", json={
    "query": "user preferences",
    "agent_id": "my-agent"
}).json()
```

**JavaScript/TypeScript:**
```typescript
const MEMORY_URL = "http://localhost:8000";
const headers = { Authorization: `Bearer ${TOKEN}`, "Content-Type": "application/json" };

// Store
await fetch(`${MEMORY_URL}/memory/intake`, {
  method: "POST", headers,
  body: JSON.stringify({ content: "User prefers dark mode", agent_id: "my-agent" })
});

// Recall
const { results } = await fetch(`${MEMORY_URL}/memory/recall`, {
  method: "POST", headers,
  body: JSON.stringify({ query: "user preferences", agent_id: "my-agent" })
}).then(r => r.json());
```

**Go:**
```go
import "gomcp/memservice"

// If you're in the same process, call the service layer directly:
result, err := memservice.Recall(ctx, mc, "my_database", memservice.RecallRequest{
    Query:   "user preferences",
    AgentID: "my-agent",
    Limit:   10,
}, nil)
```

---

## Recommended Integration Patterns

### Pattern 1: Autonomous Memory (LLM decides everything)

Give the LLM all memory tools and let it decide when to store/recall/maintain.
Best for: conversational assistants, coding agents.

```
System prompt addition:
"Call memory_get_instructions at the start of every conversation to load your
full operating instructions. At conversation start: identify the user, start a
session, check prior sessions, and recall relevant context. Use memory_intake
when you learn something reusable — include entities (key proper nouns) and tags.
Use memory_reflect at session end to promote important memories and merge duplicates."
```

For MCP clients, the LLM can call `memory_get_instructions` directly as a tool.
For REST-only agents, fetch `GET /memory/llm_tools` at startup and pass the
`agent_prompt` field as the system prompt — it contains the same instructions.

### Pattern 2: Orchestrated Memory (Code controls lifecycle)

Your orchestration code calls intake/recall around the LLM; the LLM only sees
the recalled context in its prompt. Best for: pipelines, batch processing.

```python
# Before LLM call
context = client.post("/memory/recall", json={
    "query": user_message, "agent_id": AGENT_ID
}).json()

# Inject into system prompt
system = f"Relevant memories:\n{format_memories(context['results'])}\n\n{BASE_PROMPT}"

# After LLM call — store important outputs
client.post("/memory/intake", json={
    "content": extract_learnings(llm_response),
    "agent_id": AGENT_ID, "memory_type": "learned"
})
```

### Pattern 3: Hybrid (Both)

Orchestration code handles recall injection and post-conversation cleanup;
the LLM has access to memory tools for ad-hoc storage and reflection during
the conversation. Best for: complex multi-turn agents.

---

## Dynamic Tool Discovery

### MCP Clients — Instructions at Connect Time

GoMCP sends the full operating instructions inside the MCP `initialize` response
(the `instructions` field). MCP clients that surface this field — such as
VS Code Copilot — inject the instructions into context automatically at connect
time, before any tool call is made.

```
Client connect → initialize → server returns instructions field → LLM has context
                           → tools/list → LLM sees all memory tools
```

For clients that do not surface `initialize.instructions`, or to ensure
instructions are always present regardless of client behaviour, call
`memory_get_instructions` explicitly at the start of every conversation:

```
Initialize → tools/list → tools/call(memory_get_instructions) → inject into context
```

Both paths deliver the same content from `configs/memory_instructions.md`.

### REST Clients — Dynamic Tool Discovery

Instead of hardcoding tool schemas, fetch them at agent startup:

```python
# Fetch Bedrock-compatible tool specs and agent instructions from the server
resp = httpx.get(f"{MEMORY_URL}/memory/llm_tools", headers=HEADERS)
data = resp.json()
tool_specs = data["tools"]
agent_prompt = data.get("agent_prompt", "")  # full operating instructions

# Pass tools directly to Bedrock Converse API
# Inject agent_prompt into the system prompt so the LLM knows how to use memory
response = bedrock.converse(
    modelId="anthropic.claude-sonnet-4-20250514",
    system=[{"text": agent_prompt}],
    messages=messages,
    toolConfig={"tools": tool_specs}
)
```

This ensures your agent always has the latest tool definitions and operating
instructions without redeploying client code. The `agent_prompt` field and the
MCP `initialize.instructions` field are both sourced from the same file on the
server — they stay in sync automatically when the server is updated.

---

## Multi-Agent Shared Memory

### How Sharing Works

GoMCP memories are **shared by default**. Every memory stored without `is_isolated: true`
is visible to all agents on the same database. Agents see their own isolated memories
plus the entire shared pool — not each other's isolated memories.

```
Agent A (intake, is_isolated: false)  ──►  shared pool  ◄──  Agent B (recall)
Agent A (intake, is_isolated: true)   ──►  A's shard    (invisible to B)
```

Recall automatically applies: `own memories OR not isolated` — so an agent always
sees everything it stored plus all shared memories from other agents.

### Isolation Options

**Per-memory isolation** — pass `is_isolated: true` on intake to keep a memory private:

```bash
# MCP
curl -X POST http://localhost:8000/memory/mcp \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"method": "tools/call", "params": {"name": "memory_intake", "arguments": {
    "content": "internal reasoning step",
    "is_isolated": true
  }}}'

# REST
curl -X POST http://localhost:8000/memory/intake \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"content": "internal reasoning step", "is_isolated": true}'
```

**Full agent isolation** — include `memory:isolate` in the JWT scopes to force
`is_isolated: true` on every memory the agent stores, regardless of what the caller passes:

```python
token = jwt.encode(
    {"sub": "executor-agent", "scopes": ["read", "write", "memory:isolate"]},
    base64.b64decode(AGENT_PVK),
    algorithm="HS256",
    headers={"api_key": AGENT_API_KEY}
)
```

### Discover the Sharing Model Dynamically

Rather than hardcoding assumptions about the sharing model, let the server describe itself.

**MCP clients** — call `memory_get_instructions` at the start of every conversation.
It returns the full operating model including current sharing behaviour:

```
Initialize → tools/list → tools/call(memory_get_instructions) → inject into context
```

**REST clients** — fetch `GET /memory/llm_tools` at agent startup. The `agent_prompt`
field in the response contains the same instructions:

```python
resp = httpx.get(f"{MEMORY_URL}/memory/llm_tools", headers=HEADERS)
agent_prompt = resp.json().get("agent_prompt", "")
# Inject agent_prompt into your system prompt — it describes intake, recall,
# isolation, entity tagging, session management, and all operational patterns.
```

### Common Patterns

**Shared workspace memory** (default) — store everything without `is_isolated`.
All agents on the database contribute to and draw from the same knowledge pool:

```
Planner ──intake──► shared pool ──recall──► Executor
Executor ──intake──► shared pool ──recall──► Planner
```

**Private + shared** — tag shared memories with `entities` for cross-agent retrieval;
keep reasoning private with `is_isolated: true`:

```python
# Share a decision
memory_intake(content="Decision: use approach X", entities=["project-alpha"], is_isolated=False)

# Keep scratchpad private
memory_intake(content="intermediate calc...", is_isolated=True)
```

**Fully isolated agents** — issue each agent a JWT with `memory:isolate` scope.
Agents cannot read each other's memories even if they share a database.
