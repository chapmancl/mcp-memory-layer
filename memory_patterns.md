# Memory Composition Patterns

One of the most powerful aspects of this memory system is that it does not impose a fixed
schema or application model. The storage layer provides a small set of universal fields —
`memory_type`, `tags`, `entities`, `related_docs`, `session_id`, `schema_version` — and
the agent defines what those fields mean in a given context.

This opens a design space that most agent memory systems close off: **you can invent any
structured application pattern you want, purely by deciding how to use these fields.**
A task tracker, a document knowledge base, a decision log, a research thread with branching
sub-questions, a collaborative multi-agent workflow — all of these are achievable without
any schema migration, new collection, or server extension. The agent is the application
layer. The memory system is the indexed, semantically-searchable store.

The patterns in this document describe **composable building blocks** that can be combined
into novel structures. The [TaskQueue agent]([examples/agents/task-queue.agent.md]) is used as a
worked example throughout because it exercises all five patterns simultaneously and its
design decisions are well-motivated. But the patterns themselves are general — take the
pieces you need and compose them for your own domain.

---

## The Five Composable Fields

Every memory document has these fields. They compose freely:

| Field | Purpose | Retrieved via |
|---|---|---|
| `memory_type` | Namespace + sub-type hierarchy | `memory_query filter` or `memory_recall memory_types` |
| `tags` | Filterable categorical state and discovery labels | `memory_query filter: {tags: "..."}` |
| `entities` | Named things — the implicit graph | `memory_recall entities: [...]` |
| `related_docs` | Explicit labelled edges to other memory IDs | Returned automatically alongside recall results |
| `schema_version` | Advisory payload contract, version-tracked | `memory_schema_declare` / linked via `related_docs` |

Three retrieval paths cover almost every lookup need:

| Path | Tool | Strengths |
|---|---|---|
| Semantic vector search | `memory_recall` | Discovers by meaning; works across all types |
| Deterministic field lookup | `memory_query` | Fast, exact, no embedding required |
| Graph hop | `related_docs` on any result | One hop from a hit gives a cluster of related context |

The goal is to make the right documents retrievable fast and in the right cluster — not to
build a relational database. The LLM reads the results and synthesises; the memory system
makes sure the right raw material arrives.

---

## Pattern 1 — Typed Namespaces via `memory_type`

`memory_type` is the primary namespace. Use colon-separated hierarchies to create
sub-types that share a semantic space but can be filtered independently:

```
"task"            ← the base type; filterable on its own
"task:template"   ← a sub-type in the same namespace
"task:index"      ← a singleton index document
"step"            ← a related but distinct type
"step:summary"    ← promoted, durable form of steps
```

`memory_query filter: {memory_type: "task"}` retrieves only task headers.
`memory_recall memory_types: ["task:template"]` searches only templates.
The colon hierarchy is a convention — the system treats the full string as the type —
but it gives agents a shared vocabulary that makes cross-agent collaboration predictable.

**Rule**: invent `memory_type` values freely, but keep a consistent naming scheme within
a domain. The colon prefix pattern (`domain:subtype`) composes well and avoids collisions.

---

## Pattern 2 — State in Tags

Tags support exact-match filtering via `memory_query filter: {tags: "pending"}`.
This makes tags the right place for **mutable categorical state** — anything you
need to filter on without a vector search and without payload subfield access.

The TaskQueue agent stores task status in tags:

```json
{ "tags": ["task", "pending"] }      ← created
{ "tags": ["task", "in_progress"] }  ← started (addToSet — accumulates)
{ "tags": ["task", "done"] }         ← completed
```

Because `memory_reflect operation: tag` uses `$addToSet`, old status tags accumulate.
The **most recent status tag** is the current state. This is a deliberate trade-off:
no clean `$pull` operation means you query for the most recently added tag and
accept that older ones remain. For strict state machines, encode state in `payload`
and use `patch_payload` to overwrite it — and keep a status tag for filterability.

**Tags are also discovery labels.** A `task:template` tagged `["bug-fix", "golang"]`
surfaces on `memory_recall query: "fix a race condition in Go"` because those tag
strings are embedded in the document's Atlas full-text index alongside the content.

---

## Pattern 3 — Named Things via `entities`

`entities` is the implicit graph: every proper noun that appears in a memory's `content`
should also appear in `entities`. Memories sharing an entity are implicitly linked —
`memory_recall entities: ["GoMCP"]` returns every memory ever tagged with GoMCP,
regardless of `memory_type` or semantic distance.

Use entities for:
- **People**: `["Chris", "Alice"]` — surfaces all memories about a person
- **Projects / repos**: `["GoMCP", "MongoMCP"]` — scopes a recall to a project
- **Tools / technologies**: `["MongoDB", "TurboQuant"]`
- **Concepts**: `["vector_search", "auth"]`

Combined with a query: `query: "language choice" + entities: ["GoMCP"]` — the vector
score handles relevance within the GoMCP cluster; entities handle which cluster to search.
This is faster and more precise than a pure semantic search across all memories.

**Rule**: 2–5 entities per memory. If a proper noun appears in `content`, it belongs in
`entities`. Do not over-tag with generic words — entities are for named things.

---

## Pattern 4 — Graph Links via `related_docs`

`related_docs` is a list of `{id, relation}` pairs stored on every document. It is the
explicit edge list of the memory graph. `memory_recall` automatically surfaces linked
documents as graph neighbours alongside each result — the LLM receives a cluster, not
an isolated fragment.

The relation label is free-form text. Conventions that work well:

| Relation label | Meaning |
|---|---|
| `"task"` | This document belongs to / was produced by that task |
| `"step"` | This task contains that step |
| `"task:template"` | This task was created from that template |
| `"schema"` | This template or task conforms to that schema document |
| `"summary"` | This is the summary of those steps |
| `"supersedes"` | This memory replaces an older one |
| `"source"` | This memory was derived from that source document |

**Bidirectional links**: the system does not automatically create back-links.
Always link in both directions manually:
- When storing a `step`, include `related_docs: [{id: task_id, relation: "task"}]`
- Immediately after, call `memory_reflect operation: patch_payload` on the parent task
  to append `{id: step_id, relation: "step"}` to its `related_docs`

This bidirectionality is what enables "give me this task and all its steps" from
either end of the relationship. You must usually direct the agent to do this manually.

---

## Pattern 5 — Schemas as Advisory Contracts

A schema declared with `memory_schema_declare` is itself stored as a memory
(`memory_type: "schema"`) with `payload.type_name` and `payload.fields`. This means:

- **Schemas are discoverable by semantic search** — `memory_recall query: "fields for a bug-fix task"` will find them
- **Schemas evolve with version history** — each `memory_schema_declare` call with a bumped version preserves the prior definition in `existing_versions`
- **Schemas can be linked** — a `task:template` can hold `related_docs: [{id: schema_id, relation: "schema"}]` so any agent reading the template can fetch the exact field contract
- **Violations are warnings, not errors** — `schema_warnings` are returned on intake but the write always succeeds, keeping the system resilient to schema drift

Schemas are most useful as **living documentation that agents can read and update**.
They are not enforced constraints that block writes. An agent that finds a field
consistently missing declares a new schema version. An agent that reads a template
follows the `related_docs` link to get the current field contract before writing.

---

## Full Example — The TaskQueue Pattern

The  example TaskQueue agent combines all five patterns into a coherent application. Two memory
tiers, five memory types, all composing off the same six fields:

```
SEMANTIC (permanent, cross-session)
─────────────────────────────────────────────────────────────────────
memory_type: "task:template"           ← Pattern 1: typed namespace
  tags: ["task:template", "bug-fix"]   ← Pattern 2: discovery labels
  entities: ["TaskQueue"]              ← Pattern 3: entity graph
  schema_version: "1.0"
  related_docs: [{id: schema_id, relation: "schema"}]  ← Pattern 5
  payload: { plan_template: [...], default_priority: "medium" }

memory_type: "task:index"              ← Pattern 1: singleton index
  tags: ["task-index"]
  payload: { task_ids: ["task-001", "task-002", ...] }

memory_type: "step:summary"            ← Pattern 1: promoted ephemeral
  tags: ["step:summary", "task-001"]   ← Pattern 2: scoped to task
  related_docs:
    [{id: task_id, relation: "task"},   ← Pattern 4: bidirectional
     {id: step_1_id, relation: "step"},
     {id: step_2_id, relation: "step"}]

EPISODIC (session_id = task_id, expires naturally)
─────────────────────────────────────────────────────────────────────
memory_type: "task"
  session_id: "task-2026-04-15-001"    ← session_id doubles as task_id
  tags: ["task", "pending"]            ← Pattern 2: status in tags
  entities: ["chris"]                  ← Pattern 3: owner in entity graph
  related_docs:
    [{id: template_id, relation: "task:template"},  ← Pattern 4
     {id: step_1_id,   relation: "step"},
     {id: step_2_id,   relation: "step"}]

memory_type: "step"
  session_id: "task-2026-04-15-001"    ← same session_id groups all steps
  tags: ["step", "done"]
  related_docs: [{id: task_id, relation: "task"}]   ← Pattern 4: back-link
```

**What each retrieval path gives you:**

| Goal | Tool + query |
|---|---|
| Find all pending tasks for a user | `memory_query filter: {memory_type:"task", tags:"pending"}, username: "chris"` |
| Find a template for a new task | `memory_recall query: "template for ...", memory_types: ["task:template"]` |
| Get a task and all its steps | Fetch task → follow `related_docs` where `relation == "step"` |
| Navigate from step to parent task | Follow `related_docs` where `relation == "task"` |
| Semantic search across all task work | `memory_recall query: "...", memory_types: ["task", "step", "step:summary"]` |
| Look up the task index | `memory_query filter: {memory_type: "task:index"}, username: "chris"` |

**The key compositional insight**: none of these retrieval patterns required any new
server feature. `memory_type`, `tags`, `entities`, `related_docs`, and `schema_version`
are fields that already exist on every memory document. The agent defines the
conventions; the storage layer provides the retrieval primitives. The structure
emerges from how the agent uses the fields, not from how the server enforces them.

The `content` and `payload` fields serve complementary roles that let natural language
and structured data coexist in the same document. `content` is free-form markdown — the
LLM writes it as prose, agent instructions, or a formatted context block, and it is what
gets embedded for semantic search. `payload` is a schema-driven object: typed fields, nested
structures, and machine-readable values that `memory_query` and `patch_payload` operate on.
Neither field constrains the other. A task memory can carry a full markdown plan in `content`
for the LLM to read cold, while `payload` holds `{priority, due_date, assignee}` for
deterministic filtering — both live in the same document, retrieved by the same recall call.

---

## Designing Your Own Patterns

When building a new structured memory application, work through these questions in order:

1. **What are the memory types?** Name them using `domain:subtype` hierarchy.
   Identify which are always semantic (permanent) and which are episodic (temporary).

2. **What is the session_id strategy?** If documents need to be grouped,
   a shared `session_id` is the grouping key. One natural identifier (a task ID,
   a conversation timestamp, a workspace name) becomes the `session_id` for everything
   in that group.

3. **What state needs to be filterable?** Put it in `tags`. `memory_query` can
   filter on tags without a vector search.

4. **What named things appear in the content?** Put them in `entities`.
   Consistent entity tagging builds an implicit graph that `memory_recall` can traverse
   without any explicit edge management.

5. **What documents are logically related?** Link them bidirectionally via `related_docs`.
   Choose relation labels that read naturally as edge labels in a graph
   (`"task"`, `"step"`, `"schema"`, `"supersedes"`).

6. **Is the payload shape reusable?** Declare a schema with `memory_schema_declare`.
   Link templates to their schema via `related_docs`. Bump the version when the shape evolves.

7. **What needs to survive after the session ends?** Use `memory_reflect operation: promote`
   with `keep_session: true` to lift documents from episodic to semantic while preserving
   the grouping session_id. Write a `summary`-type memory in semantic that links back to
   the promoted documents — this becomes the durable record even after the episodic
   originals expire.
