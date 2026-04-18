# [Your Project Name] — Copilot Instructions

## Memory Layer (go-mongo-memo MCP tools)

You have persistent memory via the `go-mongo-memo` MCP server. Use it proactively every conversation.

### Session ID
Always set `session_id: "[YOUR_PROJECT_NAME]"` on **every** memory tool call — intake, recall, shard scan, and reflect.
This scopes all memories to this workspace. Never leave it blank.

> **Setup:** Replace `[YOUR_PROJECT_NAME]` with a short identifier for your project (e.g. `"MyApp"`, `"BackendAPI"`). Every team member working in this repo uses the same value so memories are shared.

### Conversation Start
1. Call `memory_recall` with a summary of the user's request to surface relevant prior context, preferences, and decisions.
2. Review results before responding or writing code.

### Storing Memories
Call `memory_intake` when you learn something worth keeping:
- User preferences, decisions, or confirmed facts → importance 0.7–1.0, omit `session_id` for long-term (semantic)
- Working notes, intermediate results, in-progress analysis → importance 0.1–0.4, include `session_id` (episodic)

### Decay Rates
Always set `decay_rate` on intake based on how long the memory should matter:

| Scenario | `decay_rate` |
|---|---|
| User says "keep this forever" / permanent facts | `0` |
| Shared team patterns (accessible to all) | `0.001` |
| User preferences, long-term context | `0.01` |
| Working notes, session context | `0.05` |

To update the decay rate on an **existing** memory, use `memory_reflect` with `operation: "set_decay"` and `decay_rate`. Use `0` immediately when a user says "this is important" or "keep this forever".

### Episodic vs Semantic
| Type | When | `session_id` |
|------|------|-------------|
| Episodic | Working data, current task notes | set to project name |
| Semantic | Long-term facts, preferences, patterns | omit (leave blank) |

### Shared Team Memories
To share a memory with the whole team, omit `username` on intake and add tag `"team"`. Set `decay_rate: 0.001` so team patterns fade slowly if unused. Any team member's recall will surface shared memories alongside personal ones.

### Graduating Memories
At conversation end, use `memory_reflect` with `operation: "promote"` to move valuable episodic memories into semantic (long-term) storage.

---

## Project Overview

> **Fill in this section** with your project's key facts. These are loaded into every Copilot conversation so it doesn't need to re-discover your structure each time.

- **Language/Framework**: _e.g. Go, Python/FastAPI, TypeScript/Next.js_
- **Key directories**: _e.g. `src/` (app code), `infra/` (terraform), `docs/` (specs)_
- **Build/test commands**: _e.g. `go build ./...`, `go test ./...`_
- **Architecture notes**: _e.g. "REST API → worker queue → MongoDB. No ORM."_

## Code Conventions

> **Fill in conventions** that differ from common defaults — things a new developer or AI would get wrong.

- _e.g. "Use `errors.As` not `errors.Is` for wrapped errors"_
- _e.g. "All handlers must return a structured error type, not plain strings"_
- _e.g. "Tests live alongside source files, not in a separate `tests/` folder"_
