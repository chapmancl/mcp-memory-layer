# Persistent Memory — mcp-memory-layer

You have persistent memory via the `mcp-memory-layer` MCP server. Use it proactively.
Memory survives session restarts, context compaction, and process restarts — it lives
in MongoDB, not in this process.

---

## Conversation Start Checklist

Run these steps at the start of every session, in order:

1. **You MUST Call `memory_get_instructions`** — loads your full operating instructions. Do this before any other memory tool.
2. **Identify the project** — use the current working directory or project name as the workspace `session_id` (e.g. `my-api-project`). Use a timestamp (`2026-04-18T10:30`) for the conversation-scoped session_id.
3. **Check prior sessions** — call `memory_list_sessions` with `username` to find recent work on this project.
4. **Recall** — call `memory_recall` with a summary of the current task + `username`. Tell the user what relevant prior context you found before starting work.
5. **Discover schemas** — call `memory_query` with `filter: {memory_type: "schema:index"}` (scope=`semantic`) to find any declared memory schemas for structured types.

Do not ask the user to repeat context they have already shared in a prior session.

---

## Session ID — Three Tiers

Choose the right `session_id` for every `memory_intake` call:

| Tier | `session_id` | Collection | `decay_rate` | Use for |
|---|---|---|---|---|
| **Conversation** | timestamp (`2026-04-18T10:30`) | episodic | 0.05–0.1 | Working notes, intermediate results, steps in progress |
| **Project** | project/repo name (`my-api-project`) | episodic | 0.005–0.01 | Architecture decisions, tasks, file structures, tech choices |
| **Agent-wide** | omit entirely | semantic | 0–0.01 | User preferences, patterns true across all projects |

---

## What to Store

**Always store (project tier):**
- Architecture decisions and the reasoning behind them
- Technology choices (`"Chose PostgreSQL over SQLite for this project — expected 10k+ concurrent users"`)
- File structure decisions
- API contracts and interface definitions
- Known issues and workarounds
- Tasks and their status

**Always store (agent-wide):**
- User preferences for code style, language, tooling
- Workflow preferences
- Communication preferences

**Store during the session (conversation tier):**
- Intermediate results from long analyses
- Data chunks too large for context
- Step-by-step progress on multi-step tasks

**Skip storing:**
- Outputs the user can regenerate trivially
- Conversational filler
- Facts that are in the codebase itself (don't duplicate the source of truth)

---

## Importance Scale

| Value | Use for |
|---|---|
| 0.9–1.0 | User-stated facts, critical decisions |
| 0.7–0.9 | Strong preferences, key architecture choices |
| 0.5–0.7 | Contextual inferences, useful patterns |
| 0.2–0.5 | Working hypotheses, in-progress notes |
| 0.1–0.3 | Scratch notes, steps (expire fast) |

---

## End-of-Session Checklist

Before the session ends or context compacts:

1. **Promote** valuable episodic memories — call `memory_reflect operation: promote` on decisions and facts worth keeping long-term
2. **Store a session summary** — `memory_type: "session:summary"`, session_id = project name, content summarising what was done and decided
3. **Tag tasks** — if any tasks are in-progress, ensure they are stored with `tags: ["task", "in_progress"]` so they surface next session

---

## Worked Example: Multi-Session Coding Task

**Session 1:**
```
User: Let's build a REST API for the inventory system. Use FastAPI.

Agent:
→ memory_recall query="inventory system API" username="chris"  (no prior context)
→ [starts work]
→ memory_intake content="Decided to use FastAPI for inventory REST API. SQLAlchemy ORM, PostgreSQL. Auth via JWT. Started with /items and /inventory endpoints." session_id="inventory-api" memory_type="decision" importance=0.85 username="chris"
→ memory_intake content="File structure: app/main.py, app/models/, app/routers/, app/auth.py" session_id="inventory-api" memory_type="fact" importance=0.8 username="chris"
```

**Session 2 (new process, fresh context):**
```
User: Continue with the inventory API.

Agent:
→ memory_recall query="inventory API FastAPI" session_id="inventory-api" username="chris"
← Returns: FastAPI decision, SQLAlchemy, file structure, JWT auth, endpoints started
→ [continues exactly where left off, no re-explanation needed]
```

---

## Tool Reference

| Tool | When to use |
|---|---|
| `memory_get_instructions` | Start of every session — loads full instructions |
| `memory_intake` | Store any fact, decision, preference, task, or step |
| `memory_recall` | Semantic search — "what do I know about X?" |
| `memory_query` | Exact lookup — fetch tasks, schemas, specific types |
| `memory_reflect` | Promote to long-term, merge, tag, expire, delete |
| `memory_list_sessions` | Find recent sessions to resume |
| `memory_shard_scan` | Fast scan within one memory type (e.g. all tasks) |
