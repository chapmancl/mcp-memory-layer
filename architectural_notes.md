Most agent memory layers are built on a filesystem or SQLite. Files are slow to process and cannot be easily shared across a network. SQL cannot be reshaped or extended on demand. Neither approach can simultaneously provide fast semantic searchability and flexible, schema-free storage — which is the core requirement for agent memory that actually works.

## Why MongoDB — and Why Not SQL

Agent memory is not a tabular problem. The data an agent needs to store and retrieve does not have
a fixed schema, does not fit in rows and columns, and the most important query — *"what do I know
that is relevant to this situation?"* — has no SQL equivalent.

**Self-curation by the agent.** An agent that decides to merge two contradictory memories, expire
a stale fact, or promote a working note to long-term storage needs to write arbitrary updates to
arbitrary documents. In SQL this means table-specific UPDATE statements and careful schema knowledge.
In MongoDB, `patch_payload`, `tag`, `promote`, and `merge` are generic operations that work on any
document regardless of its memory type — the agent does not need to know the table structure.

**Schema rigidity.** Every new memory type, payload shape, or metadata field requires an ALTER TABLE
in SQL. Agents should be allowed to invent memory types dynamically (`task:template`, `step:summary`, `preference:theme`).
In MongoDB, a new field on a document requires no migration. The schema evolves with the agent.

**Vector search.** The primary retrieval mechanism is semantic similarity — comparing the embedding
of a query against the embeddings of stored memories using dot-product distance. SQL databases do
not have native vector indexes. Bolting on a separate vector store (Pinecone, Weaviate, pgvector)
means two systems to operate, two consistency models to manage, and two query paths to join at the
application layer. MongoDB Atlas Vector Search runs in the same cluster, on the same documents,
with the same auth and same query planner.

**Filtered and ranked vector search.** Useful recall is never purely semantic. "Find memories about dark mode,
but only for this user, only of type preference, only with importance above 0.5" requires
vector search *and* metadata filtering in a single index scan. Atlas Vector Search supports this
natively via pre-filter fields and RankFusion queries. Achieving the same with SQL + a vector extension requires a join between a relational filter result and a vector index — which either forces a full-scan on one side or requires complex two-pass query planning.

**Graph links without a graph database.** Memories reference each other via `related_docs` —
bidirectional labelled edges between document IDs. Retrieving a memory and its linked cluster is
a single hop: the LLM reads the IDs from `related_docs` and fetches them. No JOIN, no foreign key,
no graph traversal engine. The document model is the graph.

---

## How This System Works Today

The memory layer is exposed as **MCP tools** — the agent calls tools like `memory_intake`,
`memory_recall`, `memory_reflect`, etc. via the Model Context Protocol. The LLM decides
when to store, retrieve, and maintain memories as part of its normal tool-calling flow.

```
Agent (Bedrock / Claude / GPT)
     │
     ▼
  MCP Client  ──StreamableHTTP──►  GoMCP Server
                                      │
                                      ├── memory_get_instructions  (full operating instructions)
                                      ├── memory_intake            (write)
                                      ├── memory_recall            (semantic retrieval)
                                      ├── memory_shard_scan        (fast TQ compressed scan)
                                      ├── memory_reflect           (maintenance: promote, merge, rebuild)
                                      ├── memory_query             (deterministic field-based lookup)
                                      ├── memory_list_sessions     (list recent sessions)
                                      ├── memory_strategy_store    (save retrieval strategy)
                                      ├── memory_strategy_recall   (retrieve by strategy)
                                      └── memory_schema_declare    (declare typed payload schema)
```

The LLM autonomously decides _when_ to remember, _what_ to remember, and _how_ to
maintain its memory — through tool calls, not middleware hooks.

---

## Strategy Subsystem

Strategies are **named recall configurations** stored as regular memory documents with
`memory_type: "strategy"` in `memory_semantic`. They codify a recurring retrieval
pattern once so it can be reused by name across sessions.

### Storage model

```
memory_type  : "strategy"
strategy_key : "<name>"        ← top-level field patched after intake for fast exact lookup
collection   : memory_semantic
decay_rate   : 0               ← never expire
importance   : 0.8
username     : "_"             ← agent-scoped, not personal
```

A strategy document's `payload` holds four optional template fields:

| Field | Planned use |
|---|---|
| `shard_keys` | Explicit TQ shard keys to target (`type\|shared`, `type\|agentID`) |
| `filter_template` | Payload filter to apply after dual-path merge |
| `pipeline_template` | Aggregation pipeline template |
| `metadata_requirements` | Fields the caller must supply at recall time |

### Four lookup paths (`memory_strategy_recall`)

1. **Name** → exact `strategy_key` field lookup (fastest)
2. **Query** → vector search + tag overlap re-rank (60% vector + 40% tag overlap)
3. **Tags only** → Atlas full-text search on content and tags
4. **Nothing** → all strategies sorted by `hit_count` desc then `created_at` desc

### Application to recall

When `strategy_id` is passed on `memory_recall`, `applyStrategy()` is called in
`memservice/helpers.go` after the dual-path merge. It loads the strategy by
`strategy_key` from `memory_semantic`. **Current status: infrastructure-ready stub.**
The strategy doc is loaded but the filter/re-rank step is not yet applied — `applyStrategy`
returns results unmodified. The useful path today is to call `memory_strategy_recall`
first, extract the `shard_keys` from the strategy, and pass them to `memory_shard_scan`
for a focused TQ scan.

### Why store strategies as memories?

- They benefit from the same semantic recall as regular memories (find "a strategy for planning recalls" without knowing its name)
- They share the same decay/importance model — zero decay means they persist indefinitely
- No separate collection or index needed — `strategy_key` top-level field handles exact lookup; Atlas vector index handles discovery
- The `hit_count` sort on the default path surfaces the most-used strategies automatically

---

## Structured Memory Patterns

The five fields — `memory_type`, `tags`, `entities`, `related_docs`, and `schema` — compose
into novel application structures without any schema migration or server extension. See
[memory_patterns.md](memory_patterns.md) for the full reference: five composable patterns,
the TaskQueue agent as a worked example, and a design checklist for building your own.

---

## What the Industry Is Converging On

The pattern emerging across Mem0, Zep, and the MCP ecosystem is:

1. **Memory as a service** — not embedded in the agent process, but a dedicated
   backend that multiple agents and frameworks share
2. **Dual access** — MCP for LLM-native agents, REST for everything else
3. **LLM decides what to remember** — explicit `add()`/`search()` calls by the model,
   not automatic extraction (Zep is the exception — they do extraction server-side,
   but even they now offer an MCP wrapper)
4. **Temporal awareness** — facts change over time, old facts get invalidated
5. **Structured memory** — not just text blobs, but typed entities with relationships
6. **Cross-session persistence** — memories survive beyond a single conversation

GoMCP now covers all 6. Items 1–3 and 6 were present from the start. Item 5
(structured memory with typed entities with relationships) is implemented via the
typed payload object, the schema system (`memory_schema` / `memory_schema_declare`),
and the `entities` field with `$in` filter support on recall. Item 4 (temporal awareness) is handled by the recency weighting in the re-rank formula rather than validity intervals or
supersession logic — [see the reasoning](#why-not-full-temporal-invalidation).
The TurboQuant shard scan is a differentiator that none of the hosted solutions
offer (local in-process vector scan with cross-container sync).

---

## Temporal Knowledge Graphs — Deeper Analysis

### Design Priority: Easy, Fast, Accurate Lookup

Redundant storage is fine. The goal isn't storage efficiency — it's making recall
**trivially easy for the LLM to call, fast to execute, and accurate in what comes back**.
If the same fact lives in two documents with different angles, that's a feature, not
a problem. The LLM can synthesise overlapping results. What it can't do is recover
information that was deduplicated away or auto-invalidated by a rule that didn't
understand the context.

### What Actually Helps Recall

The useful parts of a temporal/relational model aren't the graph theory — they're
the **extra fields that make filtering and re-ranking precise**:

1. **`entities` array** — a flat list of named things this memory is about.
   Enables exact-match filtering on recall: "give me everything about GoMCP" is a
   tag filter, not a semantic search. Fast, precise, zero ambiguity.

2. **`related_docs` list** — lightweight links to other memory IDs with a relation label.
   On recall, optionally pull linked docs in one hop. The LLM gets a cluster of
   related context instead of isolated fragments.

3. **Rich `content` that embeds its own context** — instead of structured payload
   schemas the LLM has to interpret, write memories as **self-contained natural
   language** that an LLM can read cold and immediately understand.

The key insight: **the LLM is the query engine and the result interpreter.** Don't
build infrastructure that a relational database would need. Build infrastructure that
makes the right documents show up in the top-N results, and write those documents so
an LLM can read them without needing to join or traverse anything.

### Example: Storing Nuanced, Overlapping Preferences

Real knowledge is messy. Chris can prefer Go _and_ Python simultaneously for
different reasons. Go was chosen for GoMCP because of web server performance and
vector math speed where Python packages were demonstrating insufficiencies — but
Python is still the default for most new projects going forward.

Don't try to model this as scoped assertions or conditional predicates. Just store
the full context as memories the LLM can read:

**Memory 1** — the decision:
```json
{
  "content": "Chris chose Go for GoMCP. The deciding factors were web server performance and vector/math operation speed — Python packages were demonstrating insufficiencies for these workloads. This was a domain-specific choice, not a general language preference shift.",
  "memory_type": "decision",
  "tags": ["language_choice", "gomcp", "go", "python"],
  "entities": ["Chris", "GoMCP", "Go", "Python"],
  "importance": 0.8
}
```

**Memory 2** — the standing preference:
```json
{
  "content": "Chris defaults to Python for most new projects and expects to continue doing so. Go is used where Python's performance is insufficient, but Python remains the general-purpose default.",
  "memory_type": "preference",
  "tags": ["language_choice", "python", "default"],
  "entities": ["Chris", "Python", "Go"],
  "importance": 0.7
}
```

Both exist. Both are true. Both will surface on a query about language preferences.
The LLM reads both, sees they're complementary, and gives a nuanced answer. No
supersession logic needed, no validity intervals, no conflict resolution pipeline.

If a future conversation reveals Chris has switched defaults to Rust, the LLM stores
a new memory saying so. The old Python-default memory still exists — and that's fine.
The recency weighting in the re-rank formula (`0.6·similarity + 0.3·importance +
0.1·recency`) will naturally favour the newer fact. If the LLM wants to explicitly
note the change, it writes content like "Chris now defaults to Rust, replacing Python
as the general-purpose default" — the memory _is_ the context, no metadata gymnastics.

---

## How Other Systems Implement Agent Memory

### Mem0 — REST API + SDK

**Pattern:** hosted service with `add()`, `search()`, `update()`, `delete()` methods.

```python
client = MemoryClient(api_key="...")
client.add(messages, user_id="user123")
results = client.search("dietary restrictions?", filters={"user_id": "user123"})
```

- Memories extracted automatically from conversation messages
- The SDK call, not the LLM, decides what to extract
- Also offers an MCP server wrapper so the LLM _can_ decide
- Hosted. You don't run the vector store

**Tradeoff:** simple to integrate but the memory extraction logic is opaque. You don't
control what gets remembered or how it's weighted.

### Zep — Context Engineering Platform

**Pattern:** ingest-graph-assemble pipeline. Conversations and business data go in,
a temporal knowledge graph is built, and pre-assembled context blocks come out.

```python
response = client.thread.add_messages(thread_id=tid, messages=msgs, return_context=True)
# response.context contains pre-formatted summary + facts + entities
```

- Memory is a _side effect of conversation_, not an explicit tool call
- Context is assembled server-side and injected into the prompt before the LLM sees it
- Knowledge graph with entity relationships and temporal fact tracking
- The LLM doesn't manage memory — Zep does

**Tradeoff:** excellent for customer support and CRM agents where user context is
everything. But the agent has no agency over what it remembers — it's passive.

### LangChain / LangGraph — Memory Abstractions

**Pattern:** in-process Python memory classes injected into the agent's chain.

```python
memory = ConversationBufferMemory()
chain = ConversationChain(llm=llm, memory=memory)
# or with LangGraph:
checkpointer = MemorySaver()
graph = StateGraph(State).compile(checkpointer=checkpointer)
```

- Memory is a Python object in the same process as the agent loop
- Tightly coupled to the LangChain/LangGraph framework
- Various types: buffer, summary, entity, vector store backed
- Not a service — each agent instance manages its own memory state

**Tradeoff:** very flexible but framework-locked. Memory doesn't persist across
processes without explicit checkpointing, and there's no cross-agent sharing.

### OpenAI Assistants API — Platform-Managed

**Pattern:** server-side thread state with automatic file search and code interpreter.

```python
thread = client.beta.threads.create()
client.beta.threads.messages.create(thread_id=thread.id, content="...")
run = client.beta.threads.runs.create(thread_id=thread.id, assistant_id=asst.id)
```

- Conversation history is the memory — stored as thread messages
- File search / vector store retrieval is configured at assistant creation time
- No explicit "remember this" — everything in the thread is context
- Memory = message history + attached files

**Tradeoff:** zero operational burden but zero control. You can't weight, prune,
promote, or structure memories. You can't do cross-session recall.

---

## Where MCP Tools Fit

| Approach | Who decides | Who runs | Framework coupling | Cross-session |
|---|---|---|---|---|
| **Mem0** | SDK or LLM (via MCP) | Hosted service | Low (REST/SDK) | Yes |
| **Zep** | Pipeline (automatic) | Hosted service | Low (REST) | Yes |
| **LangChain** | Framework code | In-process | High (Python only) | Needs setup |
| **OpenAI Threads** | Platform | OpenAI servers | High (OpenAI only) | Within thread |
| **GoMCP (current)** | LLM (via MCP tools) | Self-hosted | Low (MCP protocol) | Yes |

MCP is the right **transport** for this system because:
- Any MCP client (Claude, ChatGPT, VS Code Copilot, Cursor, custom agents) can use it
- The protocol is standardised and vendor-neutral
- Tool definitions are self-describing (the LLM reads the schema)

But there's a gap: **not all agent frameworks speak MCP natively yet.**

---

## REST API — Dual Interface

GoMCP exposes both MCP and REST, covering all agent frameworks:

```
┌─────────────────┐     ┌──────────────────────────┐
│  MCP Clients     │     │  Non-MCP Agents           │
│  (Claude, GPT,   │     │  (LangChain, AutoGen,     │
│   Cursor, etc.)  │     │   CrewAI, Semantic Kernel, │
│                  │     │   custom Python/JS/Go)     │
└────────┬────────┘     └────────────┬───────────────┘
         │ MCP StreamableHTTP                │ REST JSON
         │                                   │
         ▼                                   ▼
┌─────────────────────────────────────────────────┐
│                 GoMCP Server                     │
│                                                  │
│   MCP handler ──►  shared memory logic  ◄── REST │
│                                                  │
│   memory_intake  │  recall  │  reflect  │  etc.  │
└─────────────────────────────────────────────────┘
```

### REST endpoints

```
POST   /memory/intake          — store a memory
POST   /memory/recall          — semantic retrieval
POST   /memory/shard_scan      — focused TQ scan
POST   /memory/reflect         — memeory promotion and linking
POST   /memory/schema          — declare a typed payload schema
POST   /memory/strategy/store  — save a retrieval strategy
POST   /memory/strategy/recall — retrieve with a named strategy
GET    /memory/llm_tools       — Bedrock toolSpec JSON for all memory tools
GET    /memory/collection_info — collection names and structure
```

The REST handlers call the same underlying `memservice` logic as the MCP tool handlers.
The MCP tools are thin adapters — transport only, no business logic.

### Why this matters

| Framework | How it consumes memory |
|---|---|
| **Bedrock / Claude / ChatGPT** | MCP tools natively |
| **LangChain / LangGraph** | REST via `requests` or a custom `Tool` wrapper |
| **CrewAI / AutoGen / Semantic Kernel** | REST — agents call memory as an HTTP tool |
| **Custom Python / JS / Go agents** | REST client — any language, any framework |
| **Mem0-style SDK** | Thin SDK wrapping the REST endpoints |

---

## Architecture — Service Layer

### How it works: thin adapters over a shared service

```
MCP request → MemoryIntakeHandler.Handle() → memservice.Intake(...)
REST request → POST /memory/intake handler  → memservice.Intake(...)
```

The `memservice` package is a plain Go package that contains all business logic.
No MCP or HTTP concerns leak into it. Both transports are thin adapters.

```go
package memservice

type IntakeRequest struct {
    Content       string
    AgentID       string
    SessionID     string
    MemoryType    string
    Importance    float64
    DecayRate     float64
    SchemaVersion string
    IsIsolated    bool
    Tags          []string
    Entities      []string
    RelatedDocs   []RelatedDoc
    Sources       []string
    Payload       map[string]any
}

type IntakeResult struct {
    ID               string
    Collection       string
    MemoryType       string
    ShardKey         string
    ShardAppended    bool
    CompressionRatio float64
    SchemaWarnings   []string
}

func Intake(ctx context.Context, mc *mongo.MongoClient, database string, req IntakeRequest) (*IntakeResult, error)
func Recall(ctx context.Context, mc *mongo.MongoClient, database string, req RecallRequest, projection bson.D) (*RecallResult, error)
func Reflect(ctx context.Context, mc *mongo.MongoClient, database string, req ReflectRequest) (*ReflectResult, error)
func Query(ctx context.Context, mc *mongo.MongoClient, database string, req QueryRequest) (*QueryResult, error)
func SchemaDeclare(ctx context.Context, mc *mongo.MongoClient, database string, req SchemaRequest) (*SchemaResult, error)
```

This separation gives you:
- **MCP handlers** — thin adapter, calls `memservice.Intake(ctx, mc, db, req)`
- **REST handlers** — thin adapter, JSON unmarshal → calls `memservice.Intake(ctx, mc, db, req)`
- **Tests** — call `memservice.Intake()` directly, no MCP/HTTP overhead


### Implementation in Existing Collections

No new collections needed. All fields below are stored on the standard memory document
in `memory_episodic` / `memory_semantic`.

| Field | Type | Purpose |
|---|---|---|
| `entities` | `[]string` | Named things this memory is about. Tag at intake — query on recall with `entities=['X']` to get the full topic cluster for X. Multikey-indexed for fast `$in` queries. |
| `related_docs` | `[]RelatedDoc{id, relation}` | Opportunistic links to other memory IDs. Supplied by the LLM when it already has IDs from a prior recall — not required. One-hop graph expansion runs automatically on recall. |
| `payload` | `map[string]any` | Free-form structured data. Validated against a declared schema when `schema_version` is set. Use dot-notation (`payload.status`) in `memory_query` filters. |

All three fields are implemented, optional, and backward-compatible.

On **intake**: the LLM provides `entities` as part of the tool call. The server
doesn't extract or infer them — the LLM has the conversational context to know
what entities matter, and it's already composing the `content` and `tags` fields.
Adding `entities: ["Chris", "GoMCP", "Go"]` is trivial for the LLM.

On **recall**: an optional `entities` filter does a compound query — vector similarity
_plus_ entity match — which is both faster (smaller candidate set) and more precise
(filters out semantically similar but topically irrelevant results). Graph neighbors
from `related_docs` are automatically fetched one hop and merged into results.

### Why `related_docs` Doesn't Work in Practice

The `related_docs` idea (each memory links to other memory IDs) sounds clean but
fails the core requirement: **easy for the LLM to accomplish.**

The problem: **the LLM doesn't know memory IDs at write time.** The typical write
flow is:

1. User says something worth remembering mid-conversation
2. LLM calls `memory_intake` with the content

The LLM has no IDs to reference because it hasn't done a recall. Expecting it to do
a speculative recall before every write — just to find linkable IDs — doubles the
tool calls and adds friction to the most common path. LLMs won't reliably do
two-step workflows when one step feels unnecessary from their perspective.

The only time the LLM _does_ have IDs is right after a `memory_recall` — but at that
point it's reading, not writing. The recall-then-write-with-links pattern exists
but it's rare and shouldn't be the foundation of the linking model.

### What Works Instead: Entities as the Implicit Graph

The `entities` field **is** the relationship model — it just doesn't look like a graph:

- Memory A: `entities: ["GoMCP", "Go", "Python"]`
- Memory B: `entities: ["Chris", "Python", "Go"]`
- Memory C: `entities: ["GoMCP", "performance"]`

These memories are implicitly linked through shared entities. On recall, when the
LLM queries with `entities: ["GoMCP"]`, it gets memories A and C. When it queries
`entities: ["Python"]`, it gets A and B. The "graph" is the entity co-occurrence
across documents — no explicit edges needed.

This gives you the clustering benefit of `related_docs` without requiring the LLM
to manage links:

```
Recall: entities=["GoMCP"] + query="language choice"
  → returns Memory A (GoMCP + Go + Python, decision context)
  → returns Memory C (GoMCP + performance)
  → LLM reads both, synthesises the full picture
```

The entity overlap _is_ the relationship. The vector similarity _is_ the relevance.
Together they retrieve the right cluster of documents. No IDs, no edges, no
two-step write flow.

### When Explicit Links Are Worth It

If the LLM happens to have memory IDs (e.g., it just did a recall and wants to store
a follow-up), it can include them as `related_docs` in the intake call. But this is
**opportunistic, not required**. The field exists for when it's convenient, not as a
primary retrieval mechanism.

The intake tool schema accepts `related_docs` as optional. The recall response
includes `_id` in every result. If the LLM connects the dots, great. If not, the
entity-based co-occurrence and vector similarity handle it.

### Why Not Full Temporal Invalidation

| Feature | Cost | Benefit for LLM recall |
|---|---|---|
| `valid_from` / `valid_to` intervals | Write-time conflict detection, supersession logic, interval queries | Low — the LLM handles contradictions better than date ranges |
| Server-side entity extraction | LLM call on every intake, entity normalisation, dedup | Low — the calling LLM already knows the entities |
| Graph traversal (multi-hop) | New query engine, adjacency indexes, path algorithms | Low — one-hop `related_docs` covers nearly all cases |
| Automatic supersession | Scope matching, mutual-exclusion rules, rollback on error | **Negative** — destroys valid coexisting facts |

### Status of Temporal and Graph Features

| Feature | Status | Notes |
|---|---|---|
| `entities` field on intake | **Done** | Optional, multikey-indexed, LLM supplies at write time |
| `entities` filter on `memory_recall` | **Done** | `$in` query, compound with vector search |
| `related_docs` opportunistic linking | **Done** | Optional on intake, one-hop expansion on recall |
| `payload` structured data + schema validation | **Done** | `memory_schema_declare` + `schema_version` on intake |
| Recency weighting in re-rank formula | **Done** | `0.6·similarity + 0.3·importance + 0.1·recency` |
| Server-side entity extraction | **Avoided** | LLM already knows the entities — extra call adds friction |
| Automatic supersession / validity intervals | **Avoided** | Destroys valid coexisting facts; recency weighting handles staleness |
| Graph traversal (multi-hop) | **Deferred** | One-hop `related_docs` covers nearly all real cases |

