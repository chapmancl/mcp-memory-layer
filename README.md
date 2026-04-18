# mcp-memory-layer

mcp-memory-layer is a Go MCP server that gives LLM agents durable, searchable memory backed by MongoDB.
It exposes memory tools over both **MCP** (Model Context Protocol) and **REST**, so any agent
framework — Claude Desktop, VS Code Copilot, Bedrock AgentCore, LangChain, CrewAI — can use the
same persistent memory layer without changes to the server.

Memory is stored as natural-language documents with vector embeddings, structured payload, tags,
entities, and graph links (`related_docs`). Retrieval combines Atlas Vector Search (broad semantic
recall) with TurboQuant compressed shard scan (fast precision recall within a semantic category).
Agents curate their own memory — deciding what to keep, promote, merge, or expire — using the same
tool interface they use to read it.

The storage layer's job is to **get the right documents in front of the LLM, fast.**
The LLM's job is to understand what they mean. Don't make the storage layer smart
about semantics — make it smart about retrieval. And don't make the LLM do extra
tool calls to maintain a graph it doesn't need — let entity co-occurrence be the
implicit graph.

The pattern that works: **store liberally, filter precisely, let the LLM interpret.**
Redundancy in storage is cheap. Wrong results from over-eager invalidation are expensive.


**Documentation**

| Document | Contents |
|---|---|
| [api_reference.md](api_reference.md) | Full REST + MCP endpoint reference, MongoDB collection schemas |
| [memory_layers.md](memory_layers.md) | Memory architecture, three-tier session model, shard lifecycle, TurboQuant |
| [memory_patterns.md](memory_patterns.md) | How to compose memory_type, tags, entities, related_docs into structured patterns |
| [integration_guide.md](integration_guide.md) | Framework integration examples (Claude, Copilot, Bedrock, LangChain, CrewAI, AutoGen) |
| [architectural_notes.md](architectural_notes.md) | Design decisions, strategy subsystem, comparison to other memory layers |

---


## Quick Start

### Requirements

| Requirement | Version | Notes |
|---|---|---|
| **Go** | 1.22+ | Only needed for local builds; Docker builds include it |
| **MongoDB Atlas** | 7.0+ | Free shared cluster works; needs Atlas Vector Search indexes |
| **Docker** | 24+ | For container builds |
| **Docker Compose** | v2 | Bundled with Docker Desktop |

You also need one of these for embeddings:

| Provider | Env var | Notes |
|---|---|---|
| VoyageAI (default) | `VOYAGEAI_API_KEY` | Via MongoDB Atlas Embedding API |
| OpenAI | `OPENAI_API_KEY` | `text-embedding-3-large` |
| Ollama | `OLLAMA_ENDPOINT` | Local; no API key needed |
| Bedrock | AWS credentials | Titan Embeddings v2; requires `bedrock` build tag (see below) |
| Mock | — | Zero vectors; for testing only |

### 1. Configure

Copy the example env file and fill in your credentials:

```bash
cp env.example .env
```

At minimum you need:

```env
MONGO_URL=cluster0.abc12.mongodb.net
MONGO_USERNAME=your_username
MONGO_PASSWORD=your_password
EMBED_PROVIDER=voyageai
VOYAGEAI_API_KEY=your_key
```

### 2. Run Locally (Go)

```bash
go mod download
go run .
```

**With AWS Bedrock embeddings:**

The Bedrock provider uses a build tag so the AWS SDK is not included in the default binary.
To compile with Bedrock support:

```bash
go build -tags bedrock -o gomcp .
```

AWS credentials are resolved via the standard SDK chain (`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`,
`~/.aws/credentials`, IAM role, SSO profile). Set `EMBED_PROVIDER=bedrock` in your `.env`.

The server starts on `http://localhost:8000` by default:
- MCP endpoint: `http://localhost:8000/{MCP_TOOL_NAME}/mcp`
- REST endpoints: `http://localhost:8000/memory/*`
- Health check: `http://localhost:8000/health`

### 3. Run with Docker

**Build and run:**
```bash
docker compose up --build
```

**Or build the image directly:**
```bash
docker build -t gomongomcp .
docker run --env-file .env -p 8000:8000 gomongomcp
```

**Rebuild after code changes:**
```bash
docker compose up --build -d
```

**Stop:**
```bash
docker compose down
```

### 4. Verify

```bash
# Health check
curl http://localhost:8000/health

# List endpoints
curl http://localhost:8000/

# Store a memory (requires auth)
curl -X POST http://localhost:8000/memory/intake \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"content": "test memory", "agent_id": "my-agent"}'

# Recall memories
curl -X POST http://localhost:8000/memory/recall \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"query": "test", "agent_id": "my-agent"}'
```

---

## Environment Variables

| Variable | Default | Required | Description |
|---|---|---|---|
| `MCP_TOOL_NAME` | `AirbnbSearch` | no | Endpoint name. Selects the `mcp_config.mcp_tools` document and sets the URL prefix (`/{name}/mcp`) |
| `SERVER_PORT` | `8000` | no | HTTP listen port |
| `IS_LOCAL` | `true` | no | When `true`, reads MongoDB credentials from env vars. When `false`, reads from AWS Secrets Manager |
| `MONGO_URL` | — | **yes** | Atlas cluster hostname only (e.g. `cluster0.abc12.mongodb.net`). No `mongodb+srv://` prefix |
| `MONGO_USERNAME` | — | **yes** (local) | Atlas database username |
| `MONGO_PASSWORD` | — | **yes** (local) | Atlas database password |
| `MONGO_CREDS` | — | **yes** (AWS) | AWS Secrets Manager secret name containing `username`, `password`, and `mongoUrl` keys |
| `EMBED_PROVIDER` | `voyageai` | no | Embedding backend: `voyageai`, `openai`, `ollama`, `bedrock`, or `mock` |
| `VOYAGEAI_API_KEY` | — | if voyageai | VoyageAI API key (used via MongoDB Atlas embedding endpoint) |
| `VOYAGEAI_QUERY_MODEL` | `voyage-4-lite` | no | VoyageAI model for query embeddings |
| `VOYAGEAI_DOC_MODEL` | `voyage-4` | no | VoyageAI model for document embeddings |
| `VOYAGEAI_DIMS` | `1024` | no | Embedding vector dimensions |
| `OPENAI_API_KEY` | — | if openai | OpenAI API key |
| `OPENAI_EMBED_MODEL` | `text-embedding-3-large` | no | OpenAI embedding model name |
| `OLLAMA_ENDPOINT` | `http://localhost:11434` | if ollama | Ollama server URL |
| `OLLAMA_MODEL` | `nomic-embed-text` | no | Ollama embedding model name |
| `BEDROCK_EMBED_MODEL` | `amazon.titan-embed-text-v2:0` | no | Bedrock model ID (only used when built with `-tags bedrock`) |

---

## Project Structure

```
.
├── main.go                      # Full build entrypoint (MCP + REST + generic MongoDB tools)
├── main_memonly.go              # //go:build memonly — memory tools only, no generic tools
├── api/
│   ├── routes.go                # REST endpoints (!memonly)
│   └── routes_memonly.go        # REST endpoints (memonly)
├── auth/
│   └── bearer.go                # JWT Bearer auth — looks up pvk in agent_identities
├── config/
│   └── settings.go              # Env var loading; selects mcp_config.mcp_tools document
├── embed/
│   ├── provider.go              # Embedding provider interface + factory
│   ├── backends.go              # VoyageAI, OpenAI, Ollama, Mock backends
│   ├── bedrock_stub.go          # //go:build !bedrock — returns "not compiled" error
│   └── bedrock_aws.go           # //go:build bedrock — AWS SDK Titan Embeddings v2
├── memservice/
│   ├── service.go               # Memory business logic (transport-agnostic)
│   └── helpers.go               # TQ compression, shard cache, applyStrategy stub
├── memory/
│   ├── get_instructions.go      # MCP: memory_get_instructions
│   ├── intake.go                # MCP: memory_intake
│   ├── recall.go                # MCP: memory_recall
│   ├── query.go                 # MCP: memory_query (deterministic field lookup)
│   ├── shard_scan.go            # MCP: memory_shard_scan (TQ compressed scan)
│   ├── reflect.go               # MCP: memory_reflect (promote, tag, merge, delete, …)
│   ├── schema.go                # MCP: memory_schema_declare
│   ├── strategy.go              # MCP: memory_strategy_store / memory_strategy_recall
│   ├── list_sessions.go         # MCP: memory_list_sessions
│   └── helpers.go               # MCP arg parsing helpers
├── mongo/
│   ├── client.go                # MongoDB client wrapper
│   ├── bootstrap.go             # Collection + index creation on startup
│   ├── endpoint_config.go       # mcp_config.mcp_tools loading + ToolDef structs
│   ├── secrets_aws.go           # //go:build aws — AWS Secrets Manager credentials
│   └── secrets_stub.go          # //go:build !aws — env var credentials
├── tools/                       # Generic MongoDB tool handlers (!memonly)
│   ├── registry.go              # Tool handler registry + MCP tool builder
│   ├── aggregate_query.go       # Aggregation pipeline tool
│   ├── vector_search.go         # Atlas Vector Search tool
│   ├── text_search.go           # Atlas full-text search tool
│   ├── upsert_document.go       # Upsert tool with template substitution
│   ├── get_collection_info.go   # Collection schema introspection
│   ├── get_unique_values.go     # Distinct values tool
│   └── geospatial_search.go     # Geo proximity search tool
├── turboquant/                  # TurboQuant vector compression codec
│   ├── turboquant.go            # Encode / decode / scan
│   ├── quantize.go              # Scalar quantization
│   └── rotation.go              # Random rotation matrix
├── configs/
│   ├── atlas_indexes.json       # Atlas Vector Search + regular index definitions
│   ├── memory_endpoint.json     # Memory endpoint tool config (loaded from file, not DB)
│   ├── memory_instructions.md   # Agent instructions served by memory_get_instructions
│   ├── turboquant_config.json   # TQ codec seed + dimensions
│   └── index_shard_seed.json    # Initial shard seed document
├── examples/
│   ├── copilot-instructions.example.md   # VS Code Copilot instructions example
│   ├── bedrock_agentcore_memory.py       # AWS Bedrock AgentCore integration example
│   └── agents/
│       ├── memory.agent.md               # Memory agent instructions
│       └── task-queue.agent.md           # TaskQueue agent instructions
├── Dockerfile.local             # Local dev multi-stage build
├── Dockerfile.aws               # AWS ECS build (includes aws + bedrock tags)
├── docker-compose.yml           # Local compose
├── docker-compose.aws.yml       # AWS compose
├── env.example                  # .env template
├── api_reference.md             # REST + MCP endpoint reference, collection schemas
├── integration_guide.md         # Framework integration examples
├── memory_layers.md             # Memory architecture, shard lifecycle, TurboQuant
├── memory_patterns.md           # Structured memory composition patterns
└── architectural_notes.md       # Design decisions and system comparisons
```

---

## Endpoints

See [api_reference.md](api_reference.md) for the full REST and MCP endpoint reference.

---

## Authentication

All mutating and data endpoints require a JWT Bearer token:

```
Authorization: Bearer <jwt>
```

The JWT header must include an `api_key` field that references an `agent_identities` document
in `mcp_config.agent_identities`. The server looks up the agent's `pvk` (base64-encoded
HMAC-SHA256 secret), verifies the token signature, and checks the `revoked` flag.

---

## Further Reading

- [api_reference.md](api_reference.md) — Complete REST + MCP endpoint reference, MongoDB collection schemas
- [memory_layers.md](memory_layers.md) — Memory architecture, three-tier session model, shard cache lifecycle, TurboQuant compression, recall strategies
- [memory_patterns.md](memory_patterns.md) — Composable memory patterns: typed namespaces, state in tags, entity graph, related_docs links, schemas
- [integration_guide.md](integration_guide.md) — Integration examples for Claude Desktop, VS Code Copilot, Bedrock AgentCore, LangChain, CrewAI, AutoGen, and more
- [architectural_notes.md](architectural_notes.md) — Design decisions, strategy subsystem, temporal knowledge graphs, comparison with other memory layers
- [mongo-examples (Python)](https://github.com/chapmancl/mongo-examples) — Additional MongoDB examples in Python, including MCP tooling and JWT token generation
