# GoMCP Memory API Reference

Base URL: `http://{host}:{port}` (default port `8000`)

All memory endpoints require a `Bearer` token in the `Authorization` header.
The token is a JWT signed with the agent's private key (HMAC-SHA256).
The `api_key` header in the JWT maps to an `agent_identities` document in MongoDB.

---

## Transport Options

| Transport | Endpoint Pattern | Protocol |
|---|---|---|
| **MCP** | `/{endpoint}/mcp` | MCP StreamableHTTP (SSE + JSON-RPC) |
| **REST** | `/memory/*` | Standard HTTP + JSON |

Both transports hit the same `memservice` business logic.
MCP is ideal for LLM tool-calling; REST is ideal for programmatic SDKs and non-MCP frameworks.

---

## Authentication

```
Authorization: Bearer <jwt>
```

The JWT header must contain `api_key` (the agent's key in `mcp_config.agent_identities`).
The server looks up the corresponding `pvk` (base64-encoded HMAC secret) and verifies
the signature. Revoked agents are rejected.

---

## Management Endpoints

### `GET /`
List all active endpoints.

**Response:**
```json
[
  { "name": "AirbnbSearch", "mcp_url": "/AirbnbSearch/mcp" }
]
```

### `GET /health`
Health check (unauthenticated).

**Response:** `{ "status": "ok" }`

### `GET /{endpoint}/health`
Endpoint-specific health check (unauthenticated).

**Response:** `{ "status": "ok", "endpoint": "AirbnbSearch" }`

### `GET /{endpoint}/reset` (auth required)
Reload tool config from MongoDB.

**Response:**
```json
{ "endpoint": "AirbnbSearch", "tools_count": 12 }
```

### `GET /{endpoint}/llm_tools` (auth required)
Returns Bedrock-compatible `toolSpec` JSON for all tools.

**Response:**
```json
{
  "tools": [
    {
      "toolSpec": {
        "name": "memory_intake",
        "description": "...",
        "inputSchema": {
          "json": {
            "type": "object",
            "properties": { ... },
            "required": ["content", "agent_id"]
          }
        }
      }
    }
  ],
  "count": 7
}
```

### `GET /tools_config` (auth required)
Returns all active endpoint names and their tool names.

---

## Memory Endpoints

### `POST /memory/intake`

Store a new memory. Automatically embeds content, compresses with TurboQuant,
and routes to `episodic` (if `session_id` is set) or `semantic` (if not).

**Request:**
```json
{
  "content": "User prefers dark mode and uses Vim keybindings",
  "agent_id": "agent-abc-123",
  "session_id": "",
  "memory_type": "preference",
  "importance": 0.8,
  "decay_rate": 0.005,
  "schema_version": "1.0",
  "tags": ["settings", "editor"],
  "sources": ["onboarding-session"],
  "payload": {
    "theme": "dark",
    "keybindings": "vim"
  }
}
```

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `content` | string | **yes** | — | Natural language content to embed and store |
| `agent_id` | string | **yes** | — | Agent identity key |
| `session_id` | string | no | `""` | If set, stored as episodic; if empty, stored as semantic |
| `memory_type` | string | no | `"general"` | Classification tag: `general`, `preference`, `fact`, `procedure`, etc. |
| `importance` | float | no | `0.5` | 0.0–1.0 weight used in recall scoring |
| `decay_rate` | float | no | `0.01` | Higher = memory ages faster in recall ranking |
| `schema_version` | string | no | `""` | Links to a schema in `schema_registry` |
| `tags` | string[] | no | `[]` | Filterable labels |
| `sources` | string[] | no | `[]` | Provenance references |
| `payload` | object | no | `{}` | Arbitrary structured data |

**Response:**
```json
{
  "id": "683a1b2c3d4e5f6a7b8c9d0e",
  "collection": "semantic",
  "memory_type": "preference",
  "shard_key": "preference|agent-abc-123",
  "tq_compressed": true,
  "compression_ratio": 21.3
}
```

---

### `POST /memory/recall`

Semantic retrieval across episodic and semantic memory. Uses Atlas Vector Search
with optional TurboQuant shard augmentation. Results are ranked by a composite
score: 60% vector similarity + 30% importance + 10% recency.

**Request:**
```json
{
  "query": "What editor settings does the user prefer?",
  "agent_id": "agent-abc-123",
  "session_id": "",
  "scope": "all",
  "limit": 10,
  "num_candidates": 150,
  "importance_threshold": 0.3,
  "include_shard_scan": true,
  "strategy_id": "",
  "memory_types": ["preference"],
  "tags": ["editor"]
}
```

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `query` | string | **yes** | — | Natural language query (embedded as a query, not a document) |
| `agent_id` | string | **yes** | — | Agent identity key |
| `session_id` | string | no | `""` | Filter to a specific session (episodic only) |
| `scope` | string | no | `"all"` | `"all"`, `"episodic"`, or `"semantic"` |
| `limit` | int | no | `10` | Max results returned |
| `num_candidates` | int | no | `150` | Atlas Vector Search candidate pool size |
| `importance_threshold` | float | no | `0.0` | Minimum importance to include |
| `include_shard_scan` | bool | no | `true` | Augment Atlas results with TQ shard scan |
| `strategy_id` | string | no | `""` | Apply a named retrieval strategy |
| `memory_types` | string[] | no | `[]` | Filter by memory type (also controls which shards to scan) |
| `tags` | string[] | no | `[]` | Filter by tags |

**Response:**
```json
{
  "results": [
    {
      "id": "683a1b2c3d4e5f6a7b8c9d0e",
      "collection": "semantic",
      "content": "User prefers dark mode and uses Vim keybindings",
      "memory_type": "preference",
      "importance": 0.8,
      "tags": ["settings", "editor"],
      "vector_score": 0.92,
      "final_score": 0.87,
      "payload": { "theme": "dark", "keybindings": "vim" },
      "created_at": "2026-04-10T14:30:00Z"
    }
  ],
  "count": 1,
  "paths_used": ["atlas_all", "tq_shard_scan"],
  "strategy_id": ""
}
```

---

### `POST /memory/shard_scan`

Direct TurboQuant compressed-vector scan against a specific shard.
Faster than Atlas Vector Search for focused, same-type queries (e.g. "all my preferences").
Optionally re-ranks by fetching full documents from Atlas.

**Request:**
```json
{
  "query": "dark mode editor settings",
  "shard_key": "preference|agent-abc-123",
  "limit": 10,
  "rerank_with_atlas": true
}
```

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `query` | string | **yes** | — | Natural language query |
| `shard_key` | string | **yes** | — | Format: `{memory_type}\|{agent_id}` |
| `limit` | int | no | `10` | Max results |
| `rerank_with_atlas` | bool | no | `false` | Fetch full docs from MongoDB after scan |

**Response:**
```json
{
  "results": [
    {
      "id": "683a1b2c3d4e5f6a7b8c9d0e",
      "scan_score": 0.89,
      "content": "User prefers dark mode and uses Vim keybindings",
      "memory_type": "preference",
      "importance": 0.8,
      "collection": "semantic"
    }
  ],
  "count": 1,
  "shard_key": "preference|agent-abc-123",
  "source": "tq_shard_scan+atlas_rerank"
}
```

---

### `POST /memory/reflect`

Autonomous memory maintenance. Supports 8 operations for the LLM to curate its own memory.

**Request (common fields):**
```json
{
  "agent_id": "agent-abc-123",
  "operation": "promote",
  "memory_ids": ["683a1b2c3d4e5f6a7b8c9d0e"]
}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `agent_id` | string | **yes** | Agent identity key |
| `operation` | string | **yes** | One of: `promote`, `demote`, `tag`, `expire`, `adjust_importance`, `merge`, `delete`, `rebuild_shard` |
| `memory_ids` | string[] | varies | ObjectID hex strings (required for all ops except `rebuild_shard`) |

#### Operations

**`promote`** — Move episodic memories to semantic (long-term).
```json
{ "agent_id": "...", "operation": "promote", "memory_ids": ["..."] }
```
Response: `{ "operation": "promote", "promoted": 3, "deleted_from_episodic": 3 }`

**`demote`** — Mark semantic memories as not promoted.
```json
{ "agent_id": "...", "operation": "demote", "memory_ids": ["..."] }
```
Response: `{ "operation": "demote", "modified": 2 }`

**`tag`** — Add tags to memories (across both collections).
```json
{ "agent_id": "...", "operation": "tag", "memory_ids": ["..."], "new_tags": ["important", "v2"] }
```
Response: `{ "operation": "tag", "modified": 5, "tags_added": ["important", "v2"] }`

**`expire`** — Set TTL on memories.
```json
{ "agent_id": "...", "operation": "expire", "memory_ids": ["..."], "expires_at": "2026-05-01T00:00:00Z" }
```
Response: `{ "operation": "expire", "modified": 2, "expires_at": "2026-05-01T00:00:00Z" }`

**`adjust_importance`** — Change importance weight.
```json
{ "agent_id": "...", "operation": "adjust_importance", "memory_ids": ["..."], "importance": 0.95 }
```
Response: `{ "operation": "adjust_importance", "modified": 1, "importance": 0.95 }`

**`merge`** — Combine multiple memories into one new semantic memory, delete originals.
```json
{
  "agent_id": "...",
  "operation": "merge",
  "memory_ids": ["id1", "id2", "id3"],
  "merge_content": "User strongly prefers dark themes across all tools",
  "merge_payload": { "confidence": "high" },
  "memory_type": "preference"
}
```
Response: `{ "operation": "merge", "new_id": "683f...", "deleted_count": 3 }`

**`delete`** — Remove memories by ID (agent-scoped).
```json
{ "agent_id": "...", "operation": "delete", "memory_ids": ["..."] }
```
Response: `{ "operation": "delete", "deleted": 2 }`

**`rebuild_shard`** — Rebuild a TurboQuant compressed index shard.
```json
{ "agent_id": "...", "operation": "rebuild_shard", "shard_key": "preference|agent-abc-123" }
```
Response: `{ "operation": "rebuild_shard", "shard_key": "preference|agent-abc-123", "member_count": 47, "compressed_bytes": 2820 }`

---

### `POST /memory/schema`

Declare or update an advisory memory schema. Schemas are versioned — existing
versions are returned in the response for lineage tracking.

**Request:**
```json
{
  "type_name": "preference",
  "version": "1.1",
  "description": "User preference memory with theme and keybinding fields",
  "fields": {
    "theme": { "type": "string", "description": "UI color theme" },
    "keybindings": { "type": "string", "description": "Editor keybinding preset" }
  }
}
```

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `type_name` | string | **yes** | — | Memory type name |
| `version` | string | no | `"1.0"` | Semantic version string |
| `description` | string | no | `""` | Human-readable description |
| `fields` | object | no | `{}` | Field definitions (advisory, not enforced) |

**Response:**
```json
{
  "id": "683b...",
  "type_name": "preference",
  "version": "1.1",
  "action": "upserted",
  "existing_versions": [
    { "version": "1.0", "description": "Initial schema", "declared_at": "...", "field_count": 1 }
  ]
}
```

---

### `POST /memory/strategy/store`

Save a named retrieval strategy. Strategies are vector-searchable so the LLM can
discover them by describing its retrieval goal.

**Request:**
```json
{
  "name": "deep_preference_scan",
  "description": "Thorough preference retrieval using shard scan + high candidate count",
  "tags": ["preference", "thorough"],
  "shard_keys": ["preference|agent-abc-123"],
  "metadata_requirements": ["importance > 0.5"],
  "pipeline_template": {},
  "filter_template": { "memory_type": "preference" }
}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | **yes** | Unique strategy name (upsert key) |
| `description` | string | **yes** | What this strategy does (used for vector search) |
| `tags` | string[] | no | Filterable labels |
| `shard_keys` | string[] | no | Which shards this strategy targets |
| `metadata_requirements` | string[] | no | Advisory human-readable requirements |
| `pipeline_template` | object | no | Aggregation pipeline template |
| `filter_template` | object | no | Filter document template |

**Response:**
```json
{
  "id": "683c...",
  "name": "deep_preference_scan",
  "shard_keys": ["preference|agent-abc-123"],
  "tags": ["preference", "thorough"],
  "action": "upserted"
}
```

---

### `POST /memory/strategy/recall`

Find retrieval strategies by semantic similarity.

**Request:**
```json
{
  "query": "I need to find all user preferences thoroughly",
  "limit": 3,
  "tags": ["preference"]
}
```

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `query` | string | **yes** | — | Natural language description of retrieval goal |
| `limit` | int | no | `3` | Max strategies to return |
| `tags` | string[] | no | `[]` | Filter strategies by tags |

**Response:**
```json
{
  "strategies": [
    {
      "strategy_id": "deep_preference_scan",
      "description": "Thorough preference retrieval using shard scan + high candidate count",
      "pipeline_template": {},
      "filter_template": { "memory_type": "preference" },
      "shard_keys": ["preference|agent-abc-123"],
      "tags": ["preference", "thorough"],
      "score": 0.94
    }
  ],
  "count": 1,
  "query": "I need to find all user preferences thoroughly"
}
```

---

## Error Responses

All endpoints return errors as plain text with appropriate HTTP status codes:

| Status | Meaning |
|---|---|
| `400` | Malformed JSON body |
| `401` | Missing or invalid Bearer token |
| `422` | Valid JSON but business logic error (missing required field, unknown operation, etc.) |
| `500` | Internal server error |

---

## MongoDB Collections

All collections live in the `mcp_config` database. Collections and indexes are created
automatically on first startup via `BootstrapCollectionsAndIndexes`.

### Memory Collections

| Collection | Purpose |
|---|---|
| `mcp_config.memory_semantic` | Long-term memories — promoted episodic, agent-wide facts, schemas, strategies. Has Atlas Vector Search index (`memory_semantic_vector_index`) and full-text search index (`memory_semantic_fulltext_index`). |
| `mcp_config.memory_episodic` | Session-scoped memories — working notes, chunks, steps, task context. Has Atlas Vector Search index (`memory_episodic_vector_index`). Filtered on `agent_id`, `username`, `session_id`, `memory_type`, `tags`, `entities`, `importance`, `expires_at`, `is_isolated`. |
| `mcp_config.memory_index_shards` | TurboQuant compressed posting lists. Each document is one shard keyed by `shard_key` (`memory_type\|shared` or `memory_type\|agentID` for isolated agents). Loaded into process memory and scanned locally; synced back to Atlas for cross-container sharing. |

### Config Collections

| Collection | Purpose |
|---|---|
| `mcp_config.mcp_tools` | Endpoint + tool configuration documents. Each document defines one named endpoint (`Name` field), its database target, and the full `tools` map describing every tool the LLM can call — parameters, handler types, required fields, index names, projections, and pre-built pipeline/filter/update templates. Loaded at startup; reloadable via `GET /{endpoint}/reset`. |
| `mcp_config.agent_identities` | Agent authentication records. Each document holds an `api_key`, HMAC-SHA256 `pvk` (base64), `scopes` array, and `revoked` flag. The JWT `api_key` header is looked up here for signature verification and scope checks. |
| `mcp_config.turboquant_config` | TurboQuant codec parameters — random rotation seed, vector dimensions, bits per dimension, codebook. Seeded from `configs/turboquant_config.json` on first startup. All containers sharing a database use the same codec. |

### `mcp_config.mcp_tools` Document Schema

```json
{
  "Name": "MyEndpoint",
  "active": true,
  "module_info": {
    "title": "Human-readable title",
    "description": "Endpoint description shown to the LLM",
    "database": "mcp_config",
    "url": "",
    "agent_prompt": "System prompt injected into the MCP server instructions"
  },
  "tools": {
    "my_tool_name": {
      "handler": "handler_type",
      "collection": "target_collection",
      "scope_required": "",
      "description": "Tool description shown to the LLM",
      "required": ["param1"],
      "parameters": {
        "param1": {
          "type": "str",
          "description": "Parameter description",
          "default": ""
        }
      },
      "index": "atlas_vector_index_name",
      "projection": { "field": 1, "_id": 0 },
      "pipeline": [],
      "filter": {},
      "update": {}
    }
  }
}
```

`handler` defaults to the tool's map key if omitted. `collection` pins the tool to a specific
collection (excluded from the LLM-visible schema); if omitted, the LLM must pass it as an argument.
`pipeline`, `filter`, and `update` accept `{{param_name}}` placeholders for template substitution.
`scope_required` enforces a JWT scope check (`""` = open, `"write"` = write scope required).
