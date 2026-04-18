# Memory Layer Architecture

## Overview

The memory system uses two parallel retrieval paths that complement each other:
- **Atlas $vectorSearch** — broad, always-fresh, network-bound
- **TurboQuant shard scan** — focused, self-synchronising across containers, one tiny timestamp check per recall then in-process dotProduct scan

Results from both paths are merged and re-ranked on every recall.

---

## Write Path (memory_intake)

```
content string
    │
    ▼
VoyageAI Embed (document model: voyage-4)
    │
    ▼
float64 vector — 1024 dims, full precision
    │
    ├──► stored as `embedding` field in MongoDB (used by Atlas $vectorSearch)
    │
    └──► compressWithTQ()
              │  reads active turboquant_config from memory.turboquant_config
              │  builds Codec(seed, dims, bits_per_dim)
              │  Codec.Encode(vector) → ~384 bytes at 3 bits/dim (21× smaller)
              │
              └──► stored as `tq_compressed` + `tq_config_id` in same document
```

Documents go to `memory.semantic` (promoted / no session_id) or `memory.episodic` (session-scoped).

---

## Read Path (memory_recall)

```
query string
    │
    ▼
VoyageAI Embed (query model: voyage-4-lite)
    │
    ├──► Atlas $vectorSearch
    │       hits memory.semantic and/or memory.episodic indexes
    │       always fresh — one network round-trip per collection
    │
    └──► TurboQuant Shard Scan  (when memory_types is specified)
              │
              ▼
         getOrLoadShard("type|shared")  ← all non-isolated memories
         getOrLoadShard("type|agentID") ← this agent's isolated memories
              │
              ▼
         FindOneProjected({updated_at: 1})  ← tiny doc, likely in WiredTiger cache
              │
              ├── timestamp matches cachedShard.updatedAt?
              │       YES → dotProduct scan in RAM  (one small network call, then pure arithmetic)
              │
              └── NO (stale or cold) → full reload of memory.index_shards
                        │  load turboquant_config by tq_config_id
                        │  reconstruct Codec(seed, dims, bits)
                        │  decode compressed_posting_list → [][]float64
                        │  store cachedShard{vectors, ids, updatedAt} in sync.Map
                        └── dotProduct scan in RAM
    │
    ▼
Merge + dedupe by _id
    │
    ▼
Re-rank: 0.6·similarity + 0.3·importance + 0.1·recency
    │
    ▼
top-N results returned
```

---

## The Shard Cache Lifecycle

### Shard Key Format

Shard keys are `{memory_type}|{agent_part}` where `agent_part` is determined at intake time:

| Memory | Key format | Example |
|---|---|---|
| Non-isolated (default) | `{type}\|shared` | `planning\|shared` |
| Isolated (`is_isolated: true`) | `{type}\|{agentID}` | `planning\|my-agent` |

This means one shared shard per memory type holds all non-isolated memories regardless of
which agent wrote them. All agents scan the same `planning|shared` shard — the recall filter
handles visibility (`$or [{agent_id: self}, {is_isolated: {$ne: true}}]`).

On recall, when `memory_types` is specified the scan runs both the agent's own isolated shard
(`type|agentID`) and the shared shard (`type|shared`) for each type. When no `memory_types`
are specified, all shards for this agent plus all `*|shared` shards are scanned.

### Cache Lifecycle

The shard cache (`sync.Map`) is process-scoped. On every `getOrLoadShard` call, a single
projected MongoDB query fetches only the `updated_at` field (~100 bytes). This is the
synchronisation signal that keeps all containers in agreement without any coordination bus.

**Cold load** — no entry in `sync.Map` for this shard key:
1. `FindOneProjected({updated_at: 1})` → get current timestamp (tiny, likely in WiredTiger RAM)
2. Full reload: read `index_shards` doc + `turboquant_config`
3. Reconstruct `Codec(seed, dims, bits)` — deterministic from seed, no matrix stored
4. Decode `compressed_posting_list` → `[][]float64`
5. Store `cachedShard{codec, vectors, ids, updatedAt}` in `sync.Map`
6. dotProduct scan in RAM

**Warm and current** — `sync.Map` hit and `cachedShard.updatedAt >= mongoUpdatedAt`:
1. `FindOneProjected({updated_at: 1})` → timestamps match
2. dotProduct scan in RAM directly — no further DB calls

**Warm but stale** — another container has run `rebuild_shard` since this container loaded:
1. `FindOneProjected({updated_at: 1})` → MongoDB timestamp is newer than `cachedShard.updatedAt`
2. Full reload (same as cold load from step 2 above)
3. New `cachedShard` replaces old entry in `sync.Map`

**rebuild_shard** — writes new `compressed_posting_list` + fresh `updated_at` to MongoDB.
No eviction call needed. All containers detect the new timestamp on their next recall
automatically. `EvictShard()` is retained for administrative/test use only.

**Staleness gap (new memories)** — memories written via `memory_intake` appear in Atlas search
immediately but are not in the shard until `rebuild_shard` runs. The dual-path merge handles
this: new memories surface via Atlas, established memories via shard scan, merged and re-ranked.

---

## TurboQuant Config (`memory.turboquant_config`)

> TurboQuant is based on Google Research's extreme vector compression technique — see [TurboQuant: Redefining AI Efficiency with Extreme Compression](https://research.google/blog/turboquant-redefining-ai-efficiency-with-extreme-compression/).

```json
{
  "seed": 42,
  "dims": 1024,
  "bits_per_dim": 3,
  "active": true
}
```

| Field | Meaning |
|---|---|
| `seed` | The entire rotation matrix compressed to 8 bytes. Stateless containers reconstruct the identical ±1 diagonal via a deterministic LCG — no matrix ever needs to be stored or transmitted. |
| `dims` | Must match the embedding model output dimension exactly (1024 for voyage-4-lite). |
| `bits_per_dim` | Compression / accuracy tradeoff. 3 bits ≈ 21× compression. Valid range: 2–8. |
| `active` | Only one config should be active at a time. |

The config is effectively a **compression schema version**. Every compressed document stores
`tq_config_id` pointing back to the config that produced it. If you change `seed` or `dims`
you must create a new config document and run `rebuild_shard` to recompress — old bytes decoded
with a different seed produce garbage.

**Do not modify** `seed`, `dims`, or `bits_per_dim` on a config that has live documents pointing to it.

---

## Thematic Task Pattern

An agent working on a focused theme (e.g. `memory_type: "planning"`) naturally benefits from
the shard cache:

1. First recall → cold-loads `"planning|shared"` shard (timestamp check + full doc read)
2. Subsequent planning recalls → one tiny timestamp network call, then pure RAM dotProduct scan
3. New planning memories written mid-session → visible via Atlas path immediately
4. At session end or on schedule → `rebuild_shard` writes new `updated_at` to MongoDB
5. Next recall on any container → timestamp mismatch detected → shard reloaded automatically

The agent's working memory for an active theme is effectively local for the scan path —
one small network call per recall to verify freshness, then arithmetic in RAM.
MongoDB remains the authoritative durable store and the synchronisation source of truth.

---

## Scaling Across Stateless Containers

The timestamp-check approach means containers self-synchronise without coordination:

```
Load balancer
    ├── Container A  →  "planning|shared" warm, updatedAt = T1
    ├── Container B  →  "planning|shared" warm, updatedAt = T1
    └── Container C  →  "planning|shared" cold

rebuild_shard runs on Container A → MongoDB updated_at becomes T2

Next recall on Container A → timestamp T2 > T1 → reload → now at T2
Next recall on Container B → timestamp T2 > T1 → reload → now at T2
Next recall on Container C → cold load → stores T2
```

No pub/sub, no Redis, no eviction broadcast. The MongoDB WiredTiger buffer pool
keeps the tiny `updated_at` projection hot — the check is a sub-millisecond
network call on a co-located cluster.

| Concern | Effect |
|---|---|
| **New container starts** | Cold-loads on first recall per shard key. All subsequent recalls pay only the timestamp check. |
| **rebuild_shard** | Writes new `updated_at`. All containers self-invalidate on next access. |
| **Session affinity** | Beneficial but no longer required for correctness. Reduces even the timestamp check by routing an agent's calls to one container consistently. |
| **Staleness window** | One recall latency — the window between a container's last access and the next timestamp check. Always bounded. |

---

## MongoDB Collections

| Collection | Purpose |
|---|---|
| `memory.semantic` | Promoted long-term memories (`is_promoted=true` or no `session_id`); also holds strategies (`memory_type=strategy`) and schemas (`memory_type=schema`, `schema:index`) |
| `memory.episodic` | Session-scoped memories (`session_id` set) |
| `memory.index_shards` | TurboQuant posting lists keyed by `type\|shared` or `type\|agentID` |
| `memory.turboquant_config` | Codec parameters (`seed`, `dims`, `bits_per_dim`) |

---

## Recall Strategies

Strategies are named recall configurations stored as ordinary memory documents:

```
memory_type : "strategy"
strategy_key: "<name>"        ← top-level field for fast exact lookup
collection  : memory_semantic
decay_rate  : 0               ← never expire
importance  : 0.8
```

They are stored in `memory_semantic` alongside long-term memories — there is no
separate strategies collection.

### Strategy lookup paths (memory_strategy_recall)

| Input | Path | Notes |
|---|---|---|
| `name` | Exact match on `strategy_key` | Fastest — single document lookup |
| `query` | Vector search + tag overlap re-rank | 60% vector score + 40% tag overlap |
| `tags` only | Atlas full-text search on content + tags | No embedding needed |
| Nothing | Find all, sort by `hit_count` desc → `created_at` desc | Returns all stored strategies |

### How strategies interact with recall

When `strategy_id` is set on `memory_recall`, `applyStrategy` is called after the
dual-path merge (Atlas vector search + TQ shard scan). It loads the strategy document
by `strategy_key` and applies it to the combined result set.

> **Current status:** `applyStrategy` is infrastructure-ready — the strategy document
> is loaded successfully — but the filter/re-rank application is a planned extension.
> The function currently returns results unmodified. Use the `shard_keys` from
> `memory_strategy_recall` to drive focused `memory_shard_scan` calls in the meantime.

### Strategy fields

| Field | Purpose |
|---|---|
| `name` / `strategy_key` | Unique identifier — passed as `strategy_id` on recall |
| `description` | Natural language — drives semantic search |
| `tags` | Cross-cutting labels — drives tag overlap re-rank |
| `shard_keys` | Explicit TQ shard keys to scan (`type\|shared`, `type\|agentID`) |
| `filter_template` | Payload filter template (planned application) |
| `pipeline_template` | Aggregation pipeline template (planned application) |
| `metadata_requirements` | Fields the calling context must supply |

---

## Compression Numbers

| Format | 1024 dims | 10,000 vectors in RAM |
|---|---|---|
| float64 raw | 8,192 bytes each | ~80 MB |
| TQ at 3 bits/dim | ~392 bytes each | ~3.7 MB |

The ~21× reduction is what makes it practical to hold large agent memory shards in-process
across many concurrent sessions without RAM pressure.
