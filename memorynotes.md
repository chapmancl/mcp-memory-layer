# GoMCP Memory Layer — Architecture & Implementation Notes

## Overview

GoMCP is a config-driven Go MCP (Model Context Protocol) server that exposes MongoDB operations as LLM-callable tools. This document describes the autonomous LLM memory layer built on top of it, combining TurboQuant vector compression, dual-path retrieval (Atlas `$vectorSearch` + in-process shard scan), and self-referential strategy embeddings.

The core design principle: **the LLM acts as its own memory curator**. It decides what to store, how to evolve schemas, which signals matter for retrieval, and then turns those retrieval strategies into vector-searchable embeddings so it can re-discover them later.

---

## Module & Dependencies

| Item | Value |
|---|---|
| Go version | 1.24.0 |
| Module | `gomcp` |
| MCP framework | `github.com/mark3labs/mcp-go v0.47.1` |
| MongoDB driver | `go.mongodb.org/mongo-driver/v2 v2.2.0` |
| JWT | `github.com/golang-jwt/jwt/v5 v5.2.1` |

---

## Package Layout

```
gomcp/
├── main.go                  # Wires embed provider; blank-imports memory/; loads WithInstructions
├── main_memonly.go          # Build-tag variant (go build -tags memonly) — memory tools only, no generic MongoDB tools
├── api/
│   ├── routes.go            # HTTP routing + JWT middleware
│   └── routes_memonly.go    # REST routes for memonly build
├── auth/
│   └── bearer.go            # Bearer token validation; scopes read from agent_identities doc
├── config/
│   └── settings.go          # Env-var config (MONGODB_URI, EMBED_PROVIDER, …)
├── mongo/
│   ├── client.go            # Full MongoDB driver wrapper (runPipeline, VectorSearch, …)
│   └── endpoint_config.go   # ToolDef, ParameterDef, LoadEndpointConfig
├── tools/
│   ├── registry.go          # ToolHandler interface, BaseHandler, Register(), BuildMCPTools()
│   ├── aggregate_query.go
│   ├── geospatial_search.go
│   ├── get_collection_info.go
│   ├── get_unique_values.go
│   ├── text_search.go
│   ├── upsert_document.go
│   └── vector_search.go
├── memory/                  # Autonomous LLM memory layer (self-registers via init())
│   ├── helpers.go           # Shared extraction helpers (extractDict, extractStringList, resolveUsername)
│   ├── get_instructions.go  # memory_get_instructions — reads configs/memory_instructions.md
│   ├── intake.go            # memory_intake tool handler
│   ├── recall.go            # memory_recall tool handler
│   ├── shard_scan.go        # memory_shard_scan tool handler
│   ├── query.go             # memory_query — deterministic field-based lookup, no embedding
│   ├── list_sessions.go     # memory_list_sessions — list recent sessions for a user
│   ├── strategy.go          # memory_strategy_store + memory_strategy_recall handlers
│   ├── reflect.go           # memory_reflect tool handler (9 curation operations)
│   └── schema.go            # memory_schema_declare tool handler
├── turboquant/
│   ├── rotation.go          # SRHT: RandomDiagonal (LCG) + Walsh–Hadamard Transform
│   ├── quantize.go          # PolarQuant angle quantization + QJL residual bit
│   └── turboquant.go        # Codec struct: Encode / Decode / DotProduct / CompressedSize
├── embed/
│   ├── provider.go          # Provider interface + New() factory (reads EMBED_PROVIDER)
│   ├── backends.go          # openai / ollama / voyageai / mock backends
│   ├── bedrock_aws.go       # AWS Bedrock embed backend (real implementation)
│   └── bedrock_stub.go      # Stub that errors at runtime (used when AWS SDK not linked)
└── configs/                 # Runtime config files (not compiled in)
    ├── memory_endpoint.json     # mcp_config.mcp_tools document (memory tools)
    ├── memory_instructions.md   # Full agent operating instructions (served by get_instructions + WithInstructions)
    ├── turboquant_config.json   # Active TQ codec parameters
    ├── index_shard_seed.json    # Template for memory.index_shards
    └── atlas_indexes.json       # Atlas vector search index definitions
```

---

## MCP Tool Registration Pattern

Tools self-register so `main.go` never needs a hardcoded list:

```go
// In each handler file's init():
func init() { tools.Register(MyHandler{}) }
```

`main.go` triggers the `memory/` package's `init()` calls via a blank import:

```go
import _ "gomcp/memory"
```

`tools.BuildMCPTools()` iterates all registered handlers, loads their `ToolDef` from `mcp_config.mcp_tools`, and registers them with the MCP server.

**ToolHandler interface** (defined in `tools/registry.go`):
```go
type ToolHandler interface {
    HandlerType() string
    ValidateToolDef(def ToolDef) error
    BuildSchema(def ToolDef) mcp.Tool
    Handle(ctx, tool ToolDef, mc *MongoClient, req mcp.CallToolRequest) (*mcp.CallToolResult, error)
}
```

---

## TurboQuant Compression

TurboQuant achieves ~21× compression (1024-dim float64 → 392 bytes at 3 bits/dim) with no matrix storage — only the seed is persisted.

### Pipeline

```
float64[1024]
    ↓ RandomDiagonal(seed)      — LCG diagonal sign flip
    ↓ WHT()                     — Walsh–Hadamard butterfly O(d log d)
    ↓ scale 1/√n               — normalise
    ↓ PolarQuant                — pair adjacent dims as (angle, radius), quantize angle
                                   to b-1 bits using arcsine-optimal centroids
    ↓ QJL 1-bit                 — residual sign bit per pair for debiasing
    → []byte (8-byte magnitude header + packed angle+QJL bits)
```

**Codec** (`turboquant/turboquant.go`):
```go
type Codec struct { Seed int64; Dims int; BitsPerDim int }

NewCodec(seed int64, dims int, bits int) (*Codec, error)
Encode(v []float64) []byte
Decode(b []byte) ([]float64, error)
DotProduct(a, b []byte) float64   // compare compressed vectors directly
CompressedSize() int               // bytes per encoded vector
```

### Persistence

Only the seed is stored in `memory.turboquant_config`. The full rotation matrix is re-derived deterministically at query time. No matrix columns are stored anywhere.

```json
{
  "seed": 7396520148234567891,
  "dims": 1024,
  "padded_dims": 1024,
  "bits_per_dim": 3,
  "active": true
}
```

---

## Embedding Provider

Selected by `EMBED_PROVIDER` environment variable (default: `voyageai`):

| Value | Backend | Notes |
|---|---|---|
| `bedrock` | AWS Bedrock (stub) | Requires `aws-sdk-go-v2` wiring; errors until implemented |
| `openai` | OpenAI HTTP API | Symmetric — same model for query and document |
| `ollama` | Ollama local HTTP | Symmetric — same model for query and document |
| `voyageai` | MongoDB Atlas Embedding API (`https://ai.mongodb.com/v1/embeddings`) | Asymmetric — separate models for query vs document |
| `mock` | Deterministic unit-sphere | For local dev and tests; no API key needed |

### Provider interfaces (`embed/provider.go`, `mongo/client.go`)

```go
// All providers implement Provider (also mirrored as mongo.Embedder to avoid import cycle).
type Provider interface {
    Embed(ctx context.Context, text string) ([]float64, error)   // query embedding
    Dims() int
}

// Optional extension for asymmetric retrieval (voyageAIProvider implements this).
// mongo.GenerateDocumentEmbedding() type-asserts to this; falls back to Embed() if absent.
type DocumentEmbedder interface {
    EmbedDocument(ctx context.Context, text string) ([]float64, error)
}
```

`mongo.MongoClient` exposes two embedding methods:
- `GenerateEmbedding(ctx, text)` — used at query time (recall, shard scan, strategy recall)
- `GenerateDocumentEmbedding(ctx, text)` — used when storing content (intake, merge, strategy store); falls back to `Embed()` for symmetric providers

Set at startup in `main.go`:
```go
mc.SetEmbedder(embed.New())
```

### Environment variables by provider

**OpenAI** (`EMBED_PROVIDER=openai`):

| Var | Default | Notes |
|---|---|---|
| `OPENAI_API_KEY` | — | Required |
| `OPENAI_EMBED_MODEL` | `text-embedding-3-large` (3072 dims) | `text-embedding-3-small` → 1536 dims |

**Ollama** (`EMBED_PROVIDER=ollama`):

| Var | Default |
|---|---|
| `OLLAMA_ENDPOINT` | `http://localhost:11434` |
| `OLLAMA_MODEL` | `nomic-embed-text` (768 dims) |

**VoyageAI** (`EMBED_PROVIDER=voyageai`):

| Var | Default | Notes |
|---|---|---|
| `VOYAGEAI_API_KEY` | — | Required; Atlas-provided key |
| `VOYAGEAI_QUERY_MODEL` | `voyage-4-lite` | Used by `Embed()` — fast, cost-efficient |
| `VOYAGEAI_DOC_MODEL` | `voyage-4` | Used by `EmbedDocument()` — higher quality for stored content |
| `VOYAGEAI_DIMS` | `1024` | Supported values: `256`, `512`, `1024`, `2048` |

VoyageAI always sends `input_type: "query"` or `input_type: "document"` to the Atlas API to enable asymmetric retrieval optimisation.

---

## MongoDB Collections (database: `memory`)

| Collection | Purpose |
|---|---|
| `episodic` | Session-scoped short-term memories; Atlas-indexed |
| `semantic` | Promoted long-term memories; also holds strategies (`memory_type=strategy`), schemas (`memory_type=schema`, `schema:index`); Atlas-indexed |
| `turboquant_config` | Active TQ codec parameters |
| `index_shards` | TQ-compressed posting lists for shard scan |

### Episodic / Semantic document shape

```json
{
  "_id": ObjectId,
  "agent_id": "string",
  "session_id": "string",          // episodic only
  "memory_type": "string",         // e.g. "fact", "conversation", "tool_result"
  "content": "string",
  "payload": { /* free-form */ },
  "embedding": [1024 × float64],
  "tq_compressed": BinData,
  "tq_config_id": ObjectId,
  "importance": 0.0–1.0,
  "decay_rate": 0.005,
  "tags": ["string"],
  "is_promoted": bool,
  "access_count": int,
  "created_at": ISODate,
  "last_accessed": ISODate,
  "expires_at": ISODate            // optional
}
```

### Index Shard document shape

```json
{
  "shard_key": "memory_type|shared",   // non-isolated (default): all agents share one shard per type
                                        // isolated: "memory_type|agentID"
  "memory_type": "string",
  "agent_id": "string",
  "tq_config_id": ObjectId,
  "centroid": [1024 × float64],
  "compressed_posting_list": BinData,   // stride = codec.CompressedSize()
  "member_ids": [ObjectId, …],
  "member_count": int,
  "updated_at": ISODate
}
```

---

## Dual-Path Retrieval Architecture

```
Query text
    ↓ embed.Provider.Embed()
    ↓
    ├── Atlas $vectorSearch ──────────────────────── (broad cross-category)
    │   collection: semantic + episodic
    │   HNSW via Atlas Vector Search index
    │   numCandidates: 150 (default)
    │
    └── TQ Shard Scan ────────────────────────────── (fast within-category)
        Two pools scanned per memory_type:
          • "memory_type|shared"   — all non-isolated memories across all agents
          • "memory_type|agentID" — this agent's isolated memories (if any)
        Loaded from memory.index_shards; cached in sync.Map per container.
        Timestamp check (FindOneProjected {updated_at:1}) on every recall —
        tiny doc, likely in WiredTiger RAM. Full reload only when stale.
        dot-product scan over decoded TQ vectors
        O(n) per shard, sub-millisecond for typical shard sizes

Both paths → merge dedup → re-rank:
    finalScore = 0.6·vectorScore + 0.3·importance + 0.1·recency
```

---

## memory/ Tool Handlers

### `memory_get_instructions`
Reads `configs/memory_instructions.md` at call time and returns the full agent operating instructions as a string. Falls back to the tool's `description` field if the file is absent. This is the MCP tool equivalent of the `initialize.instructions` path (both source from the same file). REST agents use `GET /memory/llm_tools` → `agent_prompt` instead.

### `memory_intake`
Stores new memories. Generates a document embedding (asymmetric `EmbedDocument()` for VoyageAI), TQ-compresses it, routes to `episodic` (if `session_id` set) or `semantic`. Shard key: `memory_type|shared` (default) or `memory_type|agentID` (when `is_isolated=true` or JWT scope `memory:isolate`). Validates payload against schema if `schema_version` is set. Returns the new document `_id`, `shard_key`, and `compression_ratio`.

`is_isolated` flag:
- `false` (default): memory goes into the shared shard (`type|shared`), visible to all agents on recall
- `true`: memory goes into the agent's private shard (`type|agentID`), not returned for other agents' recalls
- JWT scope `memory:isolate` forces `is_isolated=true` on all memories stored by that token

`username` scoping:
- Set to a username to scope the memory to that user
- `"_"` explicitly stores with no username (shared across all users — use for schemas, strategies, team knowledge)
- Omitting falls back to the token's agent name

### `memory_recall`
Retrieves memories by semantic similarity. Runs Atlas `$vectorSearch` on both collections in parallel with TQ shard scan (two pools: `type|shared` + `type|agentID`). Recall filter: `$or [{agent_id: self}, {is_isolated: {$ne: true}}]` — agent sees its own isolated memories plus all shared memories. Re-ranks results, bumps `access_count` asynchronously, and optionally applies a stored strategy (`strategy_id`).

### `memory_query`
Deterministic field-based lookup — no embedding generated. Use when you know IDs directly or need to filter by exact field values (e.g. `{memory_type: "schema:index"}`, `{"payload.status": "pending"}`). Supports dot-notation payload filters. Returns documents without vector scoring.

### `memory_list_sessions`
Lists recent sessions for a user by scanning `memory_episodic` for distinct `session_id` values. Returns session ID, content preview, memory count, and last updated timestamp. Primary use: cold-start recovery to find the most recent session ID for resumption.

### `memory_shard_scan`
Direct TQ dot-product scan against a named shard key. Optional `rerank_with_atlas=true` fetches full documents for the top-k hits. Used when the LLM knows the exact shard key and wants maximum speed.

### `memory_strategy_store`
Stores a named recall strategy as a regular memory document (`memory_type=strategy`, `decay_rate=0`, stored in `memory_semantic`). Patches `strategy_key` as a top-level field for fast exact lookup. Strategies are stored with `username="_"` — agent-scoped, not personal.

### `memory_strategy_recall`
Finds retrieval strategies — four paths: exact by `name` (strategy_key lookup), semantic by `query` (vector + 60/40 tag re-rank), tags-only (Atlas full-text), or no args (all strategies sorted by `hit_count` desc). Returns `pipeline_template`, `filter_template`, `shard_keys`. Pass `strategy_id` to `memory_recall` to apply (infrastructure-ready; filter application is a planned extension).

### `memory_reflect`
The LLM's autonomous curation interface. Supported operations:

| Operation | Effect |
|---|---|
| `promote` | Move episodic → semantic (copy + delete) |
| `demote` | Mark semantic as `is_promoted=false` |
| `tag` | `$addToSet` tags on any collection |
| `expire` | Set `expires_at` (RFC3339) |
| `adjust_importance` | `$set importance` |
| `set_decay` | `$set decay_rate` — use `decay_rate: 0` to make a memory permanent |
| `merge` | Re-embed combined content, insert into semantic, delete originals |
| `delete` | Permanent removal from episodic + semantic |
| `rebuild_shard` | Recompress all member vectors, write BinData to `index_shards`, update `updated_at` — all containers detect the new timestamp on next recall and self-reload |

### `memory_schema_declare`
Stores a schema declaration as a memory document (`memory_type=schema`, `decay_rate=0`, `tags=[type_name, version]`) in `memory_semantic`. Maintains a `schema:index` document (also in `memory_semantic`) whose `payload.schemas` lists all declared type names and `related_docs` links to each schema doc. Retrieve a schema with `memory_query filter={memory_type:"schema", "payload.type_name":"task"}`. Schema validation is enforced at intake time when `schema_version` is set — violations are returned as `schema_warnings` (write still succeeds).

---

## Shard Cache

```go
var shardCache sync.Map // map[shardKey string]*cachedShard
```

Shards are loaded from MongoDB on first access within a container's lifetime. On every `getOrLoadShard` call, a single projected MongoDB query (`FindOneProjected({updated_at: 1})`) checks the current timestamp — a tiny doc fetch, likely served from WiredTiger RAM.

- **Cold or stale**: full reload of the `index_shards` doc + turboquant_config, reconstruct Codec, decode compressed_posting_list → store new `cachedShard` in sync.Map.
- **Warm and current**: timestamp matches → dotProduct scan in RAM with no further DB calls.

The `rebuild_shard` operation writes a new `updated_at` to MongoDB. All containers detect the newer timestamp on their next recall and self-reload — no broadcast, no eviction call needed. `EvictShard()` is retained for administrative and test use only.

---

## Atlas Vector Search Indexes

Defined in `configs/atlas_indexes.json`. Required index names:

| Collection | Index name | Dims | Similarity |
|---|---|---|---|
| `mcp_config.memory_semantic` | `memory_semantic_vector_index` | 1024 | dotProduct |
| `mcp_config.memory_episodic` | `memory_episodic_vector_index` | 1024 | dotProduct |

> **Note:** `memory_strategies` and `memory_schemas` are not separate collections. Strategies are stored in `memory_semantic` with `memory_type='strategy'` and a `strategy_key` top-level field; schemas are stored in `memory_semantic` with `memory_type='schema'` and `payload.type_name` for the type. A `schema:index` document (also in `memory_semantic`) tracks all declared schemas. No vector index is needed for `memory_index_shards` (TurboQuant local scan, regular index only).

Create via Atlas UI or Atlas CLI using definitions in `configs/atlas_indexes.json` before using vector search tools.

---

## mongo/client.go Key Methods

| Method | Operation |
|---|---|
| `VectorSearch` | `$vectorSearch` + `$addFields{score: $meta vectorSearchScore}` |
| `TextSearch` | Atlas `$search` with wildcard path + score |
| `GeospatialSearch` | `$geoNear` + optional post-`$match` |
| `GetUniqueValues` | `$match → $group → $sort → $project` |
| `GetCollectionInfo` | `EstimatedDocumentCount` + index list + `$sample` for schema |
| `AggPipeline` | `[]bson.Raw → mongo.Pipeline`, auto-appends `$limit` |
| `UpsertDocument` | `FindOneAndUpdate` with `SetUpsert(true)`, returns new `_id` |
| `InsertDocument` | `InsertOne`, returns `InsertedID` |
| `UpdateManyDocuments` | `UpdateMany`, returns modified count |
| `DeleteManyDocuments` | `DeleteMany`, returns deleted count |
| `FindDocuments` | `Find` with optional limit + sort |
| `FindOneDocument` | `FindOne`, returns `bson.M` |
| `ReplaceDocument` | `ReplaceOne` with upsert |
| `IncrementAccessCount` | `$currentDate{last_accessed} + $inc{access_count}` |
| `GenerateEmbedding` | Delegates to `Embedder` interface |
| `SetEmbedder` | Wires the embed backend at startup |

All search methods share a single `runPipeline(ctx, db, coll, pipeline)` helper.

---

## Security Notes

### JWT Authentication

GoMCP uses **per-agent HS256 JWTs**. 
**`agent_identity` document** (collection: `mcp_config.agent_identity` or equivalent):
```json
{
  "agent_key": "<uuid4>",
  "agent_name": "webui_chatuser",
  "pvk": "<base64-encoded 32-byte secret>",
  "scope": ["read", "write", "llm:invoke"]
}
```

**JWT structure** (HS256, signed with the agent's `pvk`):
```json
// Header
{ "alg": "HS256", "api_key": "<agent_key uuid>", "typ": "JWT" }
// Payload
{ "agent_name": "<agent_name>" }
```

**Auth flow** (`auth/bearer.go`):
1. Extract Bearer token from `Authorization` header.
2. Base64-decode the JWT header; read `api_key`.
3. Look up the `agent_identity` document in MongoDB by `api_key`.
4. Base64-decode `pvk` from the document → use as HMAC-SHA256 secret.
5. Verify JWT signature. Reject if invalid or document not found.

**Token generation** (`tools/generate_jwt_token.py` in mongo-examples):
```bash
python generate_jwt_token.py \
  --agent-name my_agent \
  --agent-key <uuid>     \ # omit to generate random
  --pvk <base64-key>     \ # omit to generate random 32-byte key
  --scope read,write,llm:invoke
```
Outputs the JWT and the metadata object to insert into MongoDB as the `agent_identity` document.

### Other security considerations

- `agent_id` is derived from the JWT token (`tok.ClientID`) in all memory tool handlers — the LLM does not pass it explicitly. The token's `ClientID` is the `api_key` UUID from the `agent_identities` document.
- Scopes are read from the `agent_identities` document (authoritative), not from the JWT payload. The `memory:isolate` scope forces `is_isolated=true` on all memories stored by that token.
- `expires_at` is stored in UTC; create a TTL index on `memory.episodic.expires_at` in Atlas.
- Embedding vectors are stored alongside documents. Ensure Atlas encryption-at-rest is enabled for the `memory` database.

---

## Bootstrap Sequence

1. Insert `configs/turboquant_config.json` into `memory.turboquant_config`.
2. Insert `configs/memory_endpoint.json` into `mcp_config.mcp_tools`.
3. Create Atlas vector search indexes from `configs/atlas_indexes.json`.
4. Set `MONGODB_URI` environment variable. Set `EMBED_PROVIDER` if not using the default `voyageai`. Set provider-specific API key vars.
5. Start GoMCP: `go run main.go` (or `go build -tags memonly` for the memory-only binary).
6. On first `memory_intake` call the LLM will have a working memory system.
7. Call `memory_reflect` with `operation=rebuild_shard` after bulk imports to warm the shard cache.
