# mcp-memory-layer — OpenClaw Integration

This folder contains everything needed to connect OpenClaw to `mcp-memory-layer`
for persistent, cross-session memory backed by MongoDB Atlas.

## Why not the default OpenClaw memory?

OpenClaw's built-in memory stores context as markdown files and relies on the LLM
to decide what to save and when to search. Under context compaction, anything the
model doesn't choose to write to disk is lost permanently. For short demos this is
fine. For real multi-session work it isn't.

`mcp-memory-layer` replaces the file-based system with:
- MongoDB Atlas vector search — semantic recall across unlimited sessions
- TurboQuant compressed shard scan — fast precision recall within a type
- Episodic + semantic tiers — working memory expires naturally; important facts persist
- Explicit agent control — the agent decides what to remember, not an extraction pipeline

---

## Setup

### 1. Run the server

```bash
# Local
cp env.example .env   # fill in MONGO_URL, VOYAGEAI_API_KEY, etc.
docker compose up -d

# Verify
curl http://localhost:8000/health
```

### 2. Add to OpenClaw's MCP config

In your OpenClaw config file (`~/.openclaw/openclaw.json` or project-level `.openclaw/openclaw.json`),
add the MCP server under `mcpServers`:

```json
{
  "mcpServers": {
    "mcp-memory-layer": {
      "type": "http",
      "url": "http://localhost:8000/memory/mcp",
      "headers": {
        "Authorization": "Bearer YOUR_JWT_TOKEN"
      }
    }
  }
}
```

For a remote/AWS deployment, replace `http://localhost:8000` with your server URL.

### 3. Drop the memory agent instructions into your workspace

Copy `memory.agent.md` from this folder into your OpenClaw workspace:

```bash
cp examples/openclaw/memory.agent.md ~/.openclaw/workspace/MEMORY_AGENT.md
```

Or reference it in your `AGENTS.md`:

```markdown
## Memory
See MEMORY_AGENT.md for persistent memory instructions.
Follow the conversation-start checklist at the top of every session.
```

### 4. Verify

Start OpenClaw and confirm the tools are available:

```
> What memory tools do you have?
```

You should see: `memory_get_instructions`, `memory_intake`, `memory_recall`,
`memory_query`, `memory_reflect`, `memory_list_sessions`, and others.

---

## How it works

At the start of every session, OpenClaw follows the checklist in `MEMORY_AGENT.md`:

1. Calls `memory_get_instructions` to load the full operating instructions
2. Calls `memory_list_sessions` to find recent work
3. Calls `memory_recall` to retrieve relevant prior context for this session
4. Stores a session marker so the session is resumable

During the session, the agent stores important decisions, preferences, and
project facts as memories. At the end, it promotes valuable episodic memories
to long-term semantic storage.

Memory survives restarts, context compaction, and session boundaries — because it
lives in MongoDB, not in the OpenClaw process.

---

## Memory tiers

| Tier | `session_id` | Use for |
|---|---|---|
| **Conversation** | timestamp (`2026-04-18T10:30`) | Working notes, intermediate results, steps |
| **Project** | project name (`my-project`) | Decisions, tasks, architecture choices for this codebase |
| **Agent-wide** | omit | Preferences, patterns, facts true across all projects |

---

If you want the agent to have full control over its own memory rather than an
extraction pipeline making decisions for it, `mcp-memory-layer` is the right choice.
