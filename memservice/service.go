// Package memservice contains the shared business logic for the memory layer.
// Both MCP tool handlers and REST API handlers call into this package.
// No transport (MCP or HTTP) concerns leak into this layer.
package memservice

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"gomcp/mongo"
	"gomcp/turboquant"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ---------------------------------------------------------------------------
// Intake
// ---------------------------------------------------------------------------

// RelatedDoc is an opportunistic link from one memory to another.
// The LLM supplies these when it already has IDs from a prior recall.
type RelatedDoc struct {
	ID       string `json:"id"`
	Relation string `json:"relation"`
}

type IntakeRequest struct {
	Content       string         `json:"content"`
	AgentID       string         `json:"agent_id"`
	Username      string         `json:"username,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	MemoryType    string         `json:"memory_type,omitempty"`
	Importance    float64        `json:"importance,omitempty"`
	DecayRate     float64        `json:"decay_rate,omitempty"`
	SchemaVersion string         `json:"schema_version,omitempty"`
	IsIsolated    bool           `json:"is_isolated,omitempty"`
	Tags          []string       `json:"tags,omitempty"`
	Entities      []string       `json:"entities,omitempty"`
	RelatedDocs   []RelatedDoc   `json:"related_docs,omitempty"`
	Sources       []string       `json:"sources,omitempty"`
	Payload       map[string]any `json:"payload,omitempty"`
}

type IntakeResult struct {
	ID               string   `json:"id"`
	Collection       string   `json:"collection"`
	MemoryType       string   `json:"memory_type"`
	ShardKey         string   `json:"shard_key"`
	ShardAppended    bool     `json:"shard_appended"`
	CompressionRatio float64  `json:"compression_ratio"`
	SchemaWarnings   []string `json:"schema_warnings,omitempty"`
}

func Intake(ctx context.Context, mc *mongo.MongoClient, database string, req IntakeRequest) (*IntakeResult, error) {
	if req.Content == "" {
		return nil, fmt.Errorf("content is required")
	}
	if req.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if req.MemoryType == "" {
		req.MemoryType = "general"
	}
	if req.Importance == 0 {
		req.Importance = 0.5
	}
	if req.DecayRate == 0 {
		req.DecayRate = 0.01
	}

	// Schema validation: if schema_version is set, check payload against declared fields.
	var schemaWarnings []string
	if req.SchemaVersion != "" {
		schemaWarnings = validatePayloadAgainstSchema(ctx, mc, database, req.AgentID, req.MemoryType, req.SchemaVersion, req.Payload)
	}

	vector, err := mc.GenerateDocumentEmbedding(ctx, req.Content)
	if err != nil {
		return nil, fmt.Errorf("embedding failed: %w", err)
	}

	_, tqID, tqBytes, tqErr := compressWithTQ(ctx, mc, database, vector)
	if tqErr != nil {
		tqBytes = nil
		tqID = nil
	}

	collection := "memory_semantic"
	isPromoted := true
	if req.SessionID != "" {
		collection = "memory_episodic"
		isPromoted = false
	}

	now := bson.NewDateTimeFromTime(time.Now().UTC())
	doc := bson.D{
		{Key: "agent_id", Value: req.AgentID},
		{Key: "username", Value: req.Username},
		{Key: "session_id", Value: req.SessionID},
		{Key: "memory_type", Value: req.MemoryType},
		{Key: "schema_version", Value: req.SchemaVersion},
		{Key: "content", Value: req.Content},
		{Key: "payload", Value: req.Payload},
		{Key: "embedding", Value: vector},
		{Key: "importance", Value: req.Importance},
		{Key: "decay_rate", Value: req.DecayRate},
		{Key: "is_isolated", Value: req.IsIsolated},
		{Key: "tags", Value: req.Tags},
		{Key: "entities", Value: req.Entities},
		{Key: "related_docs", Value: req.RelatedDocs},
		{Key: "sources", Value: req.Sources},
		{Key: "is_promoted", Value: isPromoted},
		{Key: "access_count", Value: 0},
		{Key: "created_at", Value: now},
		{Key: "last_accessed", Value: now},
		{Key: "promoted_at", Value: bson.DateTime(0)},
		{Key: "expires_at", Value: bson.DateTime(0)},
	}

	id, err := mc.InsertDocument(ctx, database, collection, doc)
	if err != nil {
		return nil, fmt.Errorf("insert failed: %w", err)
	}

	// Fire-and-forget: append compressed vector to the shard.
	// Non-isolated memories go into a shared shard so all agents can scan them.
	// Isolated memories go into the agent's own shard.
	shardAgentPart := "shared"
	if req.IsIsolated {
		shardAgentPart = req.AgentID
	}
	shardKey := fmt.Sprintf("%s|%s", req.MemoryType, shardAgentPart)
	if len(tqBytes) > 0 {
		go appendToShard(context.Background(), mc, database, shardKey, id, tqID, tqBytes)
	}

	// Fire-and-forget: auto-link to similar memories for graph building.
	go autoLinkMemory(context.Background(), mc, database, collection, req.AgentID, id, vector)

	compressionRatio := 0.0
	if len(tqBytes) > 0 {
		compressionRatio = float64(len(vector)*8) / float64(len(tqBytes))
	}

	return &IntakeResult{
		ID:               fmt.Sprintf("%v", id),
		Collection:       collection,
		MemoryType:       req.MemoryType,
		ShardKey:         shardKey,
		ShardAppended:    len(tqBytes) > 0,
		CompressionRatio: compressionRatio,
		SchemaWarnings:   schemaWarnings,
	}, nil
}

// ---------------------------------------------------------------------------
// Recall
// ---------------------------------------------------------------------------

type RecallRequest struct {
	Query               string   `json:"query"`
	AgentID             string   `json:"agent_id"`
	Username            string   `json:"username,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	Scope               string   `json:"scope,omitempty"`
	Limit               int      `json:"limit,omitempty"`
	NumCandidates       int      `json:"num_candidates,omitempty"`
	ImportanceThreshold float64  `json:"importance_threshold,omitempty"`
	StrategyID          string   `json:"strategy_id,omitempty"`
	MemoryTypes         []string `json:"memory_types,omitempty"`
	Tags                []string `json:"tags,omitempty"`
	Entities            []string `json:"entities,omitempty"`
}

type RecallResultItem struct {
	ID          string  `json:"id"`
	Collection  string  `json:"collection"`
	Content     any     `json:"content"`
	MemoryType  any     `json:"memory_type"`
	Importance  any     `json:"importance"`
	Tags        any     `json:"tags"`
	Entities    any     `json:"entities"`
	RelatedDocs any     `json:"related_docs"`
	VectorScore float64 `json:"vector_score"`
	FinalScore  float64 `json:"final_score"`
	Payload     any     `json:"payload"`
	CreatedAt   string  `json:"created_at"`
}

type RecallResult struct {
	Results    []RecallResultItem `json:"results"`
	Count      int                `json:"count"`
	PathsUsed  []string           `json:"paths_used"`
	StrategyID string             `json:"strategy_id"`
}

func Recall(ctx context.Context, mc *mongo.MongoClient, database string, req RecallRequest, projection map[string]int) (*RecallResult, error) {
	if req.Query == "" {
		return nil, fmt.Errorf("query is required")
	}
	if req.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if req.Scope == "" {
		req.Scope = "all"
	}
	if req.Limit <= 0 {
		req.Limit = 10
	}
	if req.NumCandidates <= 0 {
		req.NumCandidates = 150
	}
	vector, err := mc.GenerateEmbedding(ctx, req.Query)
	if err != nil {
		return nil, fmt.Errorf("embedding failed: %w", err)
	}

	filters := buildMemoryFilters(req.AgentID, req.Username, req.SessionID, req.MemoryTypes, req.Tags, req.Entities, req.ImportanceThreshold)

	var combined []scoredMemory
	seen := map[string]bool{}

	for _, coll := range collectionsForScope(req.Scope) {
		idx := coll + "_vector_index"
		results, err := mc.VectorSearch(ctx, database, coll, idx,
			vector, filters, req.Limit, req.NumCandidates, projection)
		if err == nil {
			for _, r := range results {
				sm := scoreResult(r)
				key := fmt.Sprint(r["_id"])
				if !seen[key] {
					seen[key] = true
					sm.collection = coll
					combined = append(combined, sm)
				}
			}
		}
	}

	if len(req.MemoryTypes) > 0 {
		for _, mt := range req.MemoryTypes {
			// Agent's own shard for this memory type.
			shardResults, err := runShardScan(ctx, mc, database, mt+"|"+req.AgentID, vector, req.Limit*2)
			if err == nil {
				for _, r := range shardResults {
					key := fmt.Sprint(r.id)
					if !seen[key] {
						seen[key] = true
						combined = append(combined, r)
					}
				}
			}
			// Shared shard for this memory type.
			sharedResults, err := runShardScan(ctx, mc, database, mt+"|shared", vector, req.Limit*2)
			if err == nil {
				for _, r := range sharedResults {
					key := fmt.Sprint(r.id)
					if !seen[key] {
						seen[key] = true
						combined = append(combined, r)
					}
				}
			}
		}
	} else {
		// No memory_types specified — scan all shards for this agent plus all shared shards.
		for _, sk := range shardKeysForAgent(ctx, mc, database, req.AgentID) {
			shardResults, err := runShardScan(ctx, mc, database, sk, vector, req.Limit*2)
			if err == nil {
				for _, r := range shardResults {
					key := fmt.Sprint(r.id)
					if !seen[key] {
						seen[key] = true
						combined = append(combined, r)
					}
				}
			}
		}
		for _, sk := range shardKeysForShared(ctx, mc, database) {
			shardResults, err := runShardScan(ctx, mc, database, sk, vector, req.Limit*2)
			if err == nil {
				for _, r := range shardResults {
					key := fmt.Sprint(r.id)
					if !seen[key] {
						seen[key] = true
						combined = append(combined, r)
					}
				}
			}
		}
	}

	now := float64(time.Now().Unix())
	for i := range combined {
		imp, _ := combined[i].doc["importance"].(float64)
		decayRate, _ := combined[i].doc["decay_rate"].(float64)
		createdRaw, _ := combined[i].doc["created_at"].(bson.DateTime)
		age := now - float64(createdRaw.Time().Unix())
		if age < 0 {
			age = 0
		}
		ageDays := age / 86400.0
		effectiveImp := imp * math.Exp(-decayRate*ageDays)
		recency := 1.0 / (1.0 + ageDays)
		combined[i].finalScore = 0.6*combined[i].vectorScore + 0.3*effectiveImp + 0.1*recency
	}
	sort.Slice(combined, func(i, j int) bool { return combined[i].finalScore > combined[j].finalScore })

	// Graph expansion: one-hop neighbor fetch from related_docs links.
	// Use top results (before truncation) as seeds.
	seeds := combined
	if len(seeds) > req.Limit {
		seeds = seeds[:req.Limit]
	}
	neighbors := expandGraph(ctx, mc, database, seeds, seen)
	for i := range neighbors {
		imp, _ := neighbors[i].doc["importance"].(float64)
		decayRate, _ := neighbors[i].doc["decay_rate"].(float64)
		createdRaw, _ := neighbors[i].doc["created_at"].(bson.DateTime)
		age := now - float64(createdRaw.Time().Unix())
		if age < 0 {
			age = 0
		}
		ageDays := age / 86400.0
		effectiveImp := imp * math.Exp(-decayRate*ageDays)
		recency := 1.0 / (1.0 + ageDays)
		// Graph neighbors get a lower base score (no vector similarity),
		// but importance and recency still apply.
		neighbors[i].finalScore = 0.3*effectiveImp + 0.1*recency
	}
	combined = append(combined, neighbors...)
	sort.Slice(combined, func(i, j int) bool { return combined[i].finalScore > combined[j].finalScore })

	if len(combined) > req.Limit {
		combined = combined[:req.Limit]
	}

	if req.StrategyID != "" {
		combined = applyStrategy(ctx, mc, database, req.AgentID, req.StrategyID, combined)
	}

	// Bump access stats fire-and-forget.
	go func() {
		bgCtx := context.Background()
		for _, sm := range combined {
			if id, ok := sm.doc["_id"].(bson.ObjectID); ok {
				coll := sm.collection
				if coll == "shard" {
					coll = "memory_semantic"
				}
				_ = mc.IncrementAccessCount(bgCtx, database, coll, id)
			}
		}
	}()

	items := make([]RecallResultItem, 0, len(combined))
	for _, sm := range combined {
		items = append(items, RecallResultItem{
			ID:          fmt.Sprint(sm.doc["_id"]),
			Collection:  sm.collection,
			Content:     sm.doc["content"],
			MemoryType:  sm.doc["memory_type"],
			Importance:  sm.doc["importance"],
			Tags:        sm.doc["tags"],
			Entities:    sm.doc["entities"],
			RelatedDocs: sm.doc["related_docs"],
			VectorScore: sm.vectorScore,
			FinalScore:  sm.finalScore,
			Payload:     sm.doc["payload"],
			CreatedAt:   fmt.Sprint(sm.doc["created_at"]),
		})
	}

	return &RecallResult{
		Results:    items,
		Count:      len(items),
		PathsUsed:  pathsUsed(req.Scope, len(req.MemoryTypes) > 0),
		StrategyID: req.StrategyID,
	}, nil
}

// ---------------------------------------------------------------------------
// Query (deterministic field-based lookup — no embedding required)
// ---------------------------------------------------------------------------

type QueryRequest struct {
	AgentID  string         `json:"agent_id"`
	Username string         `json:"username,omitempty"`
	IDs      []string       `json:"ids,omitempty"`
	Filter   map[string]any `json:"filter,omitempty"`
	Scope    string         `json:"scope,omitempty"`
	SortBy   string         `json:"sort_by,omitempty"`
	SortDir  string         `json:"sort_dir,omitempty"`
	Limit    int            `json:"limit,omitempty"`
}

type QueryResultItem struct {
	ID         string `json:"id"`
	Collection string `json:"collection"`
	Content    any    `json:"content"`
	MemoryType any    `json:"memory_type"`
	Importance any    `json:"importance"`
	Tags       any    `json:"tags"`
	Entities   any    `json:"entities"`
	Payload    any    `json:"payload"`
	SessionID  any    `json:"session_id"`
	CreatedAt  string `json:"created_at"`
}

type QueryResult struct {
	Results []QueryResultItem `json:"results"`
	Count   int               `json:"count"`
}

// Query performs a deterministic field-based lookup against memory collections.
// Either ids (direct ObjectID lookup) or filter (equality conditions) must be supplied.
// The agent_id is always injected into the filter; memories marked is_shared are
// also included so agents can read cross-agent shared memories.
func Query(ctx context.Context, mc *mongo.MongoClient, database string, req QueryRequest) (*QueryResult, error) {
	if req.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if len(req.IDs) == 0 && len(req.Filter) == 0 {
		return nil, fmt.Errorf("one of ids or filter is required")
	}
	if req.Limit <= 0 {
		req.Limit = 20
	}
	if req.Limit > 200 {
		req.Limit = 200
	}

	// Auto-scope: session_id is only stored in memory_episodic — skip the semantic
	// collection entirely to avoid missed results when the limit is low.
	if req.Scope == "" || req.Scope == "all" {
		if _, hasSession := req.Filter["session_id"]; hasSession {
			req.Scope = "episodic"
		}
	}

	// Base filter — this agent's memories plus any memory not marked is_isolated.
	// Missing field (all existing data) matches {$ne: true} without any backfill.
	filter := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "agent_id", Value: req.AgentID}},
		bson.D{{Key: "is_isolated", Value: bson.D{{Key: "$ne", Value: true}}}},
	}}}
	if req.Username != "" {
		filter = append(filter, bson.E{Key: "username", Value: req.Username})
	}

	// Direct ID lookup — short-circuits field filtering.
	if len(req.IDs) > 0 {
		ids := parseObjectIDs(req.IDs)
		if len(ids) == 0 {
			return nil, fmt.Errorf("no valid ObjectIDs in ids list")
		}
		filter = append(filter, bson.E{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}})
	}

	// Field-equality filter — sanitised to prevent operator injection.
	if len(req.Filter) > 0 {
		safe, err := sanitizeQueryFilter(req.Filter)
		if err != nil {
			return nil, err
		}
		filter = append(filter, safe...)
	}

	// Sort direction.
	sortDir := -1 // desc by default
	if req.SortDir == "asc" {
		sortDir = 1
	}
	sortField := "created_at"
	switch req.SortBy {
	case "importance", "last_accessed", "access_count":
		sortField = req.SortBy
	}
	sort := bson.D{{Key: sortField, Value: sortDir}}

	var items []QueryResultItem
	seen := map[string]bool{}
	for _, coll := range collectionsForScope(req.Scope) {
		docs, err := mc.FindDocuments(ctx, database, coll, filter, req.Limit, sort)
		if err != nil {
			return nil, fmt.Errorf("query on %s failed: %w", coll, err)
		}
		for _, doc := range docs {
			key := fmt.Sprint(doc["_id"])
			if seen[key] {
				continue
			}
			seen[key] = true
			items = append(items, QueryResultItem{
				ID:         key,
				Collection: coll,
				Content:    doc["content"],
				MemoryType: doc["memory_type"],
				Importance: doc["importance"],
				Tags:       doc["tags"],
				Entities:   doc["entities"],
				Payload:    doc["payload"],
				SessionID:  doc["session_id"],
				CreatedAt:  fmt.Sprint(doc["created_at"]),
			})
		}
		if len(items) >= req.Limit {
			break
		}
	}

	if items == nil {
		items = []QueryResultItem{}
	}
	return &QueryResult{Results: items, Count: len(items)}, nil
}

// sanitizeQueryFilter converts a user-supplied filter map to a safe bson.D.
// Only primitive equality values and a whitelist of field paths are permitted —
// no MongoDB operators can be injected.
func sanitizeQueryFilter(f map[string]any) (bson.D, error) {
	allowedTopLevel := map[string]bool{
		"memory_type":    true,
		"session_id":     true,
		"username":       true,
		"importance":     true,
		"schema_version": true,
		"tags":           true,
		"entities":       true,
	}
	out := bson.D{}
	for k, v := range f {
		if strings.HasPrefix(k, "$") {
			return nil, fmt.Errorf("filter key %q is not allowed", k)
		}
		isPayload := strings.HasPrefix(k, "payload.")
		if !isPayload && !allowedTopLevel[k] {
			return nil, fmt.Errorf("filter field %q is not supported; use payload.<field> for payload subfields", k)
		}
		if err := assertFilterPrimitive(k, v); err != nil {
			return nil, err
		}
		out = append(out, bson.E{Key: k, Value: v})
	}
	return out, nil
}

func assertFilterPrimitive(key string, v any) error {
	switch v.(type) {
	case string, int, int32, int64, float32, float64, bool, nil:
		return nil
	}
	return fmt.Errorf("filter field %q: only string, number, and boolean values are supported (no nested objects)", key)
}

// ---------------------------------------------------------------------------
// ShardScan
// ---------------------------------------------------------------------------

type ShardScanRequest struct {
	Query          string `json:"query"`
	ShardKey       string `json:"shard_key"`
	Limit          int    `json:"limit,omitempty"`
	RerankWithAtlas bool  `json:"rerank_with_atlas,omitempty"`
}

type ShardScanHit struct {
	ID         string  `json:"id"`
	ScanScore  float64 `json:"scan_score"`
	Content    any     `json:"content,omitempty"`
	MemoryType any     `json:"memory_type,omitempty"`
	Importance any     `json:"importance,omitempty"`
	Collection string  `json:"collection,omitempty"`
}

type ShardScanResult struct {
	Results  []ShardScanHit `json:"results"`
	Count    int            `json:"count"`
	ShardKey string         `json:"shard_key"`
	Source   string         `json:"source"`
	Note     string         `json:"note,omitempty"`
}

func ShardScan(ctx context.Context, mc *mongo.MongoClient, database string, req ShardScanRequest) (*ShardScanResult, error) {
	if req.Query == "" {
		return nil, fmt.Errorf("query is required")
	}
	if req.ShardKey == "" {
		return nil, fmt.Errorf("shard_key is required")
	}
	if req.Limit <= 0 {
		req.Limit = 10
	}

	queryVec, err := mc.GenerateEmbedding(ctx, req.Query)
	if err != nil {
		return nil, fmt.Errorf("embedding failed: %w", err)
	}

	shard, err := getOrLoadShard(ctx, mc, database, req.ShardKey)
	if err != nil {
		return nil, fmt.Errorf("shard load failed: %w", err)
	}
	if shard == nil || len(shard.vectors) == 0 {
		return &ShardScanResult{
			Results:  []ShardScanHit{},
			Count:    0,
			ShardKey: req.ShardKey,
			Source:   "tq_shard_scan",
			Note:     "shard exists but has no members yet",
		}, nil
	}

	hits := make([]shardHit, len(shard.vectors))
	for i, v := range shard.vectors {
		hits[i] = shardHit{score: dotProduct(queryVec, v), id: shard.ids[i]}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > req.Limit {
		hits = hits[:req.Limit]
	}

	if req.RerankWithAtlas {
		return rerankHitsWithAtlas(ctx, mc, database, hits, req.ShardKey)
	}

	// Fetch full documents for every hit so the caller gets content, not just IDs.
	ids := make(bson.A, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.id)
	}
	scoreByID := map[string]float64{}
	for _, h := range hits {
		scoreByID[fmt.Sprint(h.id)] = h.score
	}

	var out []ShardScanHit
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, err := mc.FindDocuments(ctx, database, coll,
			bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
			len(ids), nil)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			key := fmt.Sprint(doc["_id"])
			out = append(out, ShardScanHit{
				ID:         key,
				ScanScore:  scoreByID[key],
				Content:    doc["content"],
				MemoryType: doc["memory_type"],
				Importance: doc["importance"],
				Collection: coll,
			})
		}
	}

	// Fall back in the unlikely case both lookups fail.
	if out == nil {
		out = make([]ShardScanHit, len(hits))
		for i, h := range hits {
			out[i] = ShardScanHit{ID: fmt.Sprint(h.id), ScanScore: h.score}
		}
	}

	return &ShardScanResult{
		Results:  out,
		Count:    len(out),
		ShardKey: req.ShardKey,
		Source:   "tq_shard_scan",
	}, nil
}

type shardHit struct {
	score float64
	id    any
}

func rerankHitsWithAtlas(ctx context.Context, mc *mongo.MongoClient, database string, hits []shardHit, shardKey string) (*ShardScanResult, error) {
	ids := make(bson.A, 0, len(hits))
	for _, h := range hits {
		if oid, ok := h.id.(bson.ObjectID); ok {
			ids = append(ids, oid)
		}
	}
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, err := mc.FindDocuments(ctx, database, coll,
			bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
			len(ids), nil)
		if err == nil && len(docs) > 0 {
			out := make([]ShardScanHit, 0, len(docs))
			for _, doc := range docs {
				scanScore := 0.0
				for _, h := range hits {
					if fmt.Sprint(h.id) == fmt.Sprint(doc["_id"]) {
						scanScore = h.score
						break
					}
				}
				out = append(out, ShardScanHit{
					ID:         fmt.Sprint(doc["_id"]),
					ScanScore:  scanScore,
					Content:    doc["content"],
					MemoryType: doc["memory_type"],
					Importance: doc["importance"],
					Collection: coll,
				})
			}
			return &ShardScanResult{
				Results:  out,
				Count:    len(out),
				ShardKey: shardKey,
				Source:   "tq_shard_scan+atlas_rerank",
			}, nil
		}
	}
	return nil, fmt.Errorf("atlas rerank: no documents found")
}

// ---------------------------------------------------------------------------
// ShardList — list shard members in insertion order (no embedding required)
// ---------------------------------------------------------------------------

type ShardListRequest struct {
	ShardKey string `json:"shard_key"`
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

type ShardListResult struct {
	Results  []ShardScanHit `json:"results"`
	Count    int            `json:"count"`
	Total    int            `json:"total"`
	ShardKey string         `json:"shard_key"`
	Source   string         `json:"source"`
}

func ShardList(ctx context.Context, mc *mongo.MongoClient, database string, req ShardListRequest) (*ShardListResult, error) {
	if req.ShardKey == "" {
		return nil, fmt.Errorf("shard_key is required")
	}
	if req.Limit <= 0 {
		req.Limit = 50
	}

	shard, err := getOrLoadShard(ctx, mc, database, req.ShardKey)
	if err != nil {
		return nil, fmt.Errorf("shard load failed: %w", err)
	}
	if shard == nil || len(shard.ids) == 0 {
		return &ShardListResult{
			Results:  []ShardScanHit{},
			Count:    0,
			Total:    0,
			ShardKey: req.ShardKey,
			Source:   "tq_shard_list",
		}, nil
	}

	total := len(shard.ids)
	start := req.Offset
	if start >= total {
		return &ShardListResult{
			Results:  []ShardScanHit{},
			Count:    0,
			Total:    total,
			ShardKey: req.ShardKey,
			Source:   "tq_shard_list",
		}, nil
	}
	end := start + req.Limit
	if end > total {
		end = total
	}
	page := shard.ids[start:end]

	ids := make(bson.A, 0, len(page))
	for _, id := range page {
		ids = append(ids, id)
	}

	// Preserve insertion-order position for result ordering.
	positionByID := map[string]int{}
	for i, id := range page {
		positionByID[fmt.Sprint(id)] = i
	}

	hits := make([]ShardScanHit, len(page))
	found := map[string]bool{}
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, err := mc.FindDocuments(ctx, database, coll,
			bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
			len(ids), nil)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			key := fmt.Sprint(doc["_id"])
			if found[key] {
				continue
			}
			found[key] = true
			pos := positionByID[key]
			hits[pos] = ShardScanHit{
				ID:         key,
				ScanScore:  0,
				Content:    doc["content"],
				MemoryType: doc["memory_type"],
				Importance: doc["importance"],
				Collection: coll,
			}
		}
	}

	// Fill any gaps where the document lookup failed (deleted docs etc.)
	out := make([]ShardScanHit, 0, len(page))
	for i, h := range hits {
		if h.ID == "" {
			out = append(out, ShardScanHit{ID: fmt.Sprint(page[i])})
		} else {
			out = append(out, h)
		}
	}

	return &ShardListResult{
		Results:  out,
		Count:    len(out),
		Total:    total,
		ShardKey: req.ShardKey,
		Source:   "tq_shard_list",
	}, nil
}

// ---------------------------------------------------------------------------
// Reflect
// ---------------------------------------------------------------------------

type ReflectRequest struct {
	AgentID      string         `json:"agent_id"`
	Username     string         `json:"username,omitempty"`
	Operation    string         `json:"operation"`
	MemoryIDs    []string       `json:"memory_ids,omitempty"`
	NewTags      []string       `json:"new_tags,omitempty"`
	ExpiresAt    string         `json:"expires_at,omitempty"`
	Importance   float64        `json:"importance,omitempty"`
	DecayRate    float64        `json:"decay_rate"`
	MergeContent string         `json:"merge_content,omitempty"`
	MergePayload map[string]any `json:"merge_payload,omitempty"`
	PatchPayload map[string]any `json:"patch_payload,omitempty"`
	MemoryType   string         `json:"memory_type,omitempty"`
	ShardKey     string         `json:"shard_key,omitempty"`
	KeepSession  bool           `json:"keep_session,omitempty"`
}

type ReflectResult struct {
	Operation string `json:"operation"`
	Data      map[string]any `json:"data"`
}

func Reflect(ctx context.Context, mc *mongo.MongoClient, database string, req ReflectRequest) (*ReflectResult, error) {
	if req.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if req.Operation == "" {
		return nil, fmt.Errorf("operation is required")
	}

	ids := parseObjectIDs(req.MemoryIDs)

	switch req.Operation {
	case "promote":
		return promote(ctx, mc, database, req.AgentID, ids, req.KeepSession)
	case "demote":
		return demote(ctx, mc, database, req.AgentID, ids)
	case "tag":
		return tag(ctx, mc, database, ids, req.NewTags)
	case "expire":
		return expire(ctx, mc, database, ids, req.ExpiresAt)
	case "adjust_importance":
		return adjustImportance(ctx, mc, database, ids, req.Importance)
	case "merge":
		return merge(ctx, mc, database, req.AgentID, ids, req.MergeContent, req.MergePayload, req.MemoryType)
	case "delete":
		return deleteMemories(ctx, mc, database, req.AgentID, ids)
	case "set_decay":
		return setDecay(ctx, mc, database, ids, req.DecayRate)
	case "patch_payload":
		return patchPayload(ctx, mc, database, req.AgentID, ids, req.PatchPayload)
	case "rebuild_shard":
		return rebuildShard(ctx, mc, database, req.ShardKey)
	default:
		return nil, fmt.Errorf("unknown operation %q", req.Operation)
	}
}

func setDecay(ctx context.Context, mc *mongo.MongoClient, db string, ids []bson.ObjectID, decayRate float64) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for set_decay")
	}
	if decayRate < 0 {
		return nil, fmt.Errorf("decay_rate is required for set_decay (use 0 for permanent, 0.001 for slow decay)")
	}
	update := bson.D{{Key: "$set", Value: bson.D{{Key: "decay_rate", Value: decayRate}}}}
	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}
	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.UpdateManyDocuments(ctx, db, coll, filter, update)
		total += n
	}
	return &ReflectResult{Operation: "set_decay", Data: map[string]any{"modified": total, "decay_rate": decayRate}}, nil
}

func promote(ctx context.Context, mc *mongo.MongoClient, db, agentID string, ids []bson.ObjectID, keepSession bool) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for promote")
	}
	now := bson.NewDateTimeFromTime(time.Now().UTC())
	filter := bson.D{
		{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "agent_id", Value: agentID},
	}
	docs, err := mc.FindDocuments(ctx, db, "memory_episodic", filter, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("fetch memory_episodic failed: %w", err)
	}
	promoted := 0
	for _, doc := range docs {
		doc["is_promoted"] = true
		doc["promoted_at"] = now
		if !keepSession {
			doc["session_id"] = ""
		}
		if _, err := mc.InsertDocument(ctx, db, "memory_semantic", mapToBsonD(doc)); err == nil {
			promoted++
		}
	}
	deleted, _ := mc.DeleteManyDocuments(ctx, db, "memory_episodic", bson.D{
		{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "agent_id", Value: agentID},
	})
	return &ReflectResult{Operation: "promote", Data: map[string]any{
		"promoted": promoted, "deleted_from_episodic": deleted,
	}}, nil
}

func demote(ctx context.Context, mc *mongo.MongoClient, db, agentID string, ids []bson.ObjectID) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for demote")
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "is_promoted", Value: false},
		{Key: "promoted_at", Value: bson.DateTime(0)},
	}}}
	n, err := mc.UpdateManyDocuments(ctx, db, "memory_semantic",
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}, {Key: "agent_id", Value: agentID}},
		update)
	if err != nil {
		return nil, fmt.Errorf("demote failed: %w", err)
	}
	return &ReflectResult{Operation: "demote", Data: map[string]any{"modified": n}}, nil
}

func tag(ctx context.Context, mc *mongo.MongoClient, db string, ids []bson.ObjectID, tags []string) (*ReflectResult, error) {
	if len(ids) == 0 || len(tags) == 0 {
		return nil, fmt.Errorf("memory_ids and new_tags required for tag")
	}
	update := bson.D{{Key: "$addToSet", Value: bson.D{
		{Key: "tags", Value: bson.D{{Key: "$each", Value: tags}}},
	}}}
	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}
	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.UpdateManyDocuments(ctx, db, coll, filter, update)
		total += n
	}
	return &ReflectResult{Operation: "tag", Data: map[string]any{"modified": total, "tags_added": tags}}, nil
}

func expire(ctx context.Context, mc *mongo.MongoClient, db string, ids []bson.ObjectID, expiresAt string) (*ReflectResult, error) {
	if len(ids) == 0 || expiresAt == "" {
		return nil, fmt.Errorf("memory_ids and expires_at required for expire")
	}
	t, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return nil, fmt.Errorf("invalid expires_at format, use RFC3339: %w", err)
	}
	update := bson.D{{Key: "$set", Value: bson.D{
		{Key: "expires_at", Value: bson.NewDateTimeFromTime(t)},
	}}}
	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}
	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.UpdateManyDocuments(ctx, db, coll, filter, update)
		total += n
	}
	return &ReflectResult{Operation: "expire", Data: map[string]any{"modified": total, "expires_at": expiresAt}}, nil
}

func adjustImportance(ctx context.Context, mc *mongo.MongoClient, db string, ids []bson.ObjectID, importance float64) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for adjust_importance")
	}
	update := bson.D{{Key: "$set", Value: bson.D{{Key: "importance", Value: importance}}}}
	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}
	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.UpdateManyDocuments(ctx, db, coll, filter, update)
		total += n
	}
	return &ReflectResult{Operation: "adjust_importance", Data: map[string]any{"modified": total, "importance": importance}}, nil
}

func merge(ctx context.Context, mc *mongo.MongoClient, db, agentID string, ids []bson.ObjectID, mergeContent string, mergePayload map[string]any, memType string) (*ReflectResult, error) {
	if len(ids) == 0 || mergeContent == "" {
		return nil, fmt.Errorf("memory_ids and merge_content required for merge")
	}
	if memType == "" {
		memType = "general"
	}
	vector, err := mc.GenerateDocumentEmbedding(ctx, mergeContent)
	if err != nil {
		return nil, fmt.Errorf("merge embedding failed: %w", err)
	}
	_, tqID, tqBytes, _ := compressWithTQ(ctx, mc, db, vector)

	now := bson.NewDateTimeFromTime(time.Now().UTC())
	doc := bson.D{
		{Key: "agent_id", Value: agentID},
		{Key: "session_id", Value: ""},
		{Key: "memory_type", Value: memType},
		{Key: "content", Value: mergeContent},
		{Key: "payload", Value: mergePayload},
		{Key: "embedding", Value: vector},
		{Key: "importance", Value: 0.8},
		{Key: "decay_rate", Value: 0.005},
		{Key: "tags", Value: bson.A{"merged"}},
		{Key: "sources", Value: objectIDsToStrings(ids)},
		{Key: "is_promoted", Value: true},
		{Key: "access_count", Value: 0},
		{Key: "created_at", Value: now},
		{Key: "last_accessed", Value: now},
	}
	newID, err := mc.InsertDocument(ctx, db, "memory_semantic", doc)
	if err != nil {
		return nil, fmt.Errorf("merge insert failed: %w", err)
	}

	// Fire-and-forget: append merged vector to shard.
	shardKey := fmt.Sprintf("%s|%s", memType, agentID)
	if len(tqBytes) > 0 {
		go appendToShard(context.Background(), mc, db, shardKey, newID, tqID, tqBytes)
	}

	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}
	var deleted int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.DeleteManyDocuments(ctx, db, coll, filter)
		deleted += n
	}
	return &ReflectResult{Operation: "merge", Data: map[string]any{
		"new_id": fmt.Sprintf("%v", newID), "deleted_count": deleted,
	}}, nil
}

func patchPayload(ctx context.Context, mc *mongo.MongoClient, db, agentID string, ids []bson.ObjectID, patch map[string]any) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for patch_payload")
	}
	if len(patch) == 0 {
		return nil, fmt.Errorf("patch_payload must have at least one field")
	}

	// Build $set entries for each payload.<key> using dot-notation for atomic partial update.
	setFields := bson.D{}
	for k, v := range patch {
		setFields = append(setFields, bson.E{Key: "payload." + k, Value: v})
	}
	update := bson.D{{Key: "$set", Value: setFields}}
	filter := bson.D{
		{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "agent_id", Value: agentID},
	}

	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.UpdateManyDocuments(ctx, db, coll, filter, update)
		total += n
	}
	if total == 0 {
		return nil, fmt.Errorf("no matching documents found for agent")
	}
	return &ReflectResult{Operation: "patch_payload", Data: map[string]any{"modified": total}}, nil
}

func deleteMemories(ctx context.Context, mc *mongo.MongoClient, db, agentID string, ids []bson.ObjectID) (*ReflectResult, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("memory_ids required for delete")
	}
	filter := bson.D{
		{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}},
		{Key: "agent_id", Value: agentID},
	}
	var total int64
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		n, _ := mc.DeleteManyDocuments(ctx, db, coll, filter)
		total += n
	}
	return &ReflectResult{Operation: "delete", Data: map[string]any{"deleted": total}}, nil
}

func rebuildShard(ctx context.Context, mc *mongo.MongoClient, db, shardKey string) (*ReflectResult, error) {
	if shardKey == "" {
		return nil, fmt.Errorf("shard_key is required for rebuild_shard")
	}
	parts := strings.SplitN(shardKey, "|", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("shard key must be 'memory_type|agent_id'")
	}
	memType, agentID := parts[0], parts[1]

	cfgDoc, err := mc.FindOneDocument(ctx, db, "memory_turboquant_config",
		bson.D{{Key: "active", Value: true}})
	if err != nil || cfgDoc == nil {
		return nil, fmt.Errorf("no active memory_turboquant_config")
	}
	seed, _ := cfgDoc["seed"].(int64)
	dims, _ := toInt(cfgDoc["dims"])
	bits, _ := toInt(cfgDoc["bits_per_dim"])
	if bits == 0 {
		bits = 3
	}
	codec, err := turboquant.NewCodec(seed, dims, bits)
	if err != nil {
		return nil, fmt.Errorf("codec init failed: %w", err)
	}

	filter := bson.D{
		{Key: "agent_id", Value: agentID},
		{Key: "memory_type", Value: memType},
	}
	var allDocs []bson.M
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, _ := mc.FindDocuments(ctx, db, coll, filter, 0, nil)
		allDocs = append(allDocs, docs...)
	}

	var centroid []float64
	var packed []byte
	var memberIDs bson.A

	for _, doc := range allDocs {
		raw, _ := doc["embedding"].(bson.A)
		vec := bsonAToFloat64(raw)
		if len(vec) == 0 {
			continue
		}
		if len(centroid) == 0 {
			centroid = make([]float64, len(vec))
		}
		for i, x := range vec {
			centroid[i] += x
		}
		packed = append(packed, codec.Encode(vec)...)
		memberIDs = append(memberIDs, doc["_id"])
	}

	if n := len(allDocs); n > 0 {
		for i := range centroid {
			centroid[i] /= float64(n)
		}
	}

	now := bson.NewDateTimeFromTime(time.Now().UTC())
	shardDoc := bson.D{
		{Key: "_id", Value: shardKey},
		{Key: "memory_type", Value: memType},
		{Key: "agent_id", Value: agentID},
		{Key: "tq_config_id", Value: cfgDoc["_id"]},
		{Key: "centroid", Value: centroid},
		{Key: "compressed_posting_list", Value: bson.Binary{Subtype: 0x00, Data: packed}},
		{Key: "member_ids", Value: memberIDs},
		{Key: "member_count", Value: len(memberIDs)},
		{Key: "updated_at", Value: now},
	}

	if err := mc.ReplaceDocument(ctx, db, "memory_index_shards",
		bson.D{{Key: "_id", Value: shardKey}}, shardDoc); err != nil {
		return nil, fmt.Errorf("shard write failed: %w", err)
	}

	return &ReflectResult{Operation: "rebuild_shard", Data: map[string]any{
		"shard_key": shardKey, "member_count": len(memberIDs), "compressed_bytes": len(packed),
	}}, nil
}

// ---------------------------------------------------------------------------
// Strategy
// ---------------------------------------------------------------------------

type StrategyStoreRequest struct {
	AgentID              string         `json:"agent_id"`
	Name                 string         `json:"name"`
	Description          string         `json:"description"`
	Tags                 []string       `json:"tags,omitempty"`
	ShardKeys            []string       `json:"shard_keys,omitempty"`
	MetadataRequirements []string       `json:"metadata_requirements,omitempty"`
	PipelineTemplate     map[string]any `json:"pipeline_template,omitempty"`
	FilterTemplate       map[string]any `json:"filter_template,omitempty"`
}

type StrategyStoreResult struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	ShardKeys []string `json:"shard_keys"`
	Tags      []string `json:"tags"`
	Action    string   `json:"action"`
}

func StrategyStore(ctx context.Context, mc *mongo.MongoClient, database string, req StrategyStoreRequest) (*StrategyStoreResult, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if req.Description == "" {
		return nil, fmt.Errorf("description is required")
	}

	// Flat memory_type so Atlas can filter directly and all strategies share one shard.
	// Name is stored as the first tag so tag-overlap scoring and keyword search both work.
	allTags := append([]string{req.Name}, req.Tags...)

	payload := map[string]any{
		"pipeline_template":     req.PipelineTemplate,
		"filter_template":       req.FilterTemplate,
		"shard_keys":            req.ShardKeys,
		"metadata_requirements": req.MetadataRequirements,
	}

	result, err := Intake(ctx, mc, database, IntakeRequest{
		Content:    req.Description,
		AgentID:    req.AgentID,
		MemoryType: "strategy",
		Importance: 0.8,
		DecayRate:  0,
		Tags:       allTags,
		Payload:    payload,
	})
	if err != nil {
		return nil, fmt.Errorf("strategy store failed: %w", err)
	}

	// Patch strategy_key as a top-level field by _id.
	// result.ID is fmt.Sprintf("%v", bson.ObjectID) → `ObjectID("hex...")`, so strip the wrapper.
	rawHex := strings.TrimPrefix(result.ID, "ObjectID(\"")
	rawHex = strings.TrimSuffix(rawHex, "\")")
	if oid, parseErr := bson.ObjectIDFromHex(rawHex); parseErr == nil {
		_, _ = mc.UpdateOneDocument(ctx, database, result.Collection,
			bson.D{{Key: "_id", Value: oid}},
			bson.D{{Key: "$set", Value: bson.D{{Key: "strategy_key", Value: req.Name}}}},
			false)
	}

	return &StrategyStoreResult{
		ID:        result.ID,
		Name:      req.Name,
		ShardKeys: req.ShardKeys,
		Tags:      allTags,
		Action:    "stored",
	}, nil
}

type StrategyRecallRequest struct {
	Name  string   `json:"name,omitempty"`
	Query string   `json:"query,omitempty"`
	Limit int      `json:"limit,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

type StrategyRecallItem struct {
	StrategyID       string `json:"strategy_id"`
	Description      string `json:"description"`
	PipelineTemplate any    `json:"pipeline_template"`
	FilterTemplate   any    `json:"filter_template"`
	ShardKeys        any    `json:"shard_keys"`
	Tags             any    `json:"tags"`
	Score            any    `json:"score"`
}

type StrategyRecallResult struct {
	Strategies []StrategyRecallItem `json:"strategies"`
	Count      int                  `json:"count"`
	Query      string               `json:"query"`
}

func StrategyRecall(ctx context.Context, mc *mongo.MongoClient, database string, req StrategyRecallRequest) (*StrategyRecallResult, error) {
	if req.Limit <= 0 {
		req.Limit = 3
	}

	// Helper: convert raw bson.M rows → StrategyRecallItems.
	toItem := func(r bson.M, score float64) (StrategyRecallItem, bool) {
		name, _ := r["strategy_key"].(string)
		if name == "" {
			return StrategyRecallItem{}, false
		}
		content, _ := r["content"].(string)
		payload, _ := r["payload"].(bson.M)
		return StrategyRecallItem{
			StrategyID:       name,
			Description:      content,
			PipelineTemplate: payload["pipeline_template"],
			FilterTemplate:   payload["filter_template"],
			ShardKeys:        payload["shard_keys"],
			Tags:             r["tags"],
			Score:            score,
		}, true
	}

	var rawResults []bson.M

	switch {
	// ── Path 1: name provided → exact lookup by strategy_key ─────────────────
	case req.Name != "":
		doc, err := mc.FindOneDocument(ctx, database, "memory_semantic",
			bson.D{
				{Key: "memory_type", Value: "strategy"},
				{Key: "strategy_key", Value: req.Name},
			})
		if err != nil {
			return nil, fmt.Errorf("strategy exact lookup failed: %w", err)
		}
		if doc != nil {
			rawResults = []bson.M{doc}
		}

	// ── Path 2: query provided → vector search + tag overlap re-rank ──────────
	case req.Query != "":
		vector, err := mc.GenerateEmbedding(ctx, req.Query)
		if err != nil {
			return nil, fmt.Errorf("embedding failed: %w", err)
		}

		filters := []any{[]any{"memory_type", "strategy"}}
		if len(req.Tags) > 0 {
			filters = append(filters, []any{"tags", bson.D{{Key: "$in", Value: req.Tags}}})
		}
		numCandidates := req.Limit * 10
		if numCandidates < 20 {
			numCandidates = 20
		}
		fetchLimit := req.Limit * 3

		vs, err := mc.VectorSearch(ctx, database, "memory_semantic",
			"memory_semantic_vector_index", vector, filters, fetchLimit, numCandidates, nil)
		if err != nil {
			return nil, fmt.Errorf("strategy vector search failed: %w", err)
		}

		type scored struct {
			item  StrategyRecallItem
			score float64
		}
		candidates := make([]scored, 0, len(vs))
		for _, r := range vs {
			vectorScore, _ := r["score"].(float64)
			finalScore := vectorScore
			if len(req.Tags) > 0 {
				docTags := toStringSlice(r["tags"])
				matches := tagOverlapCount(req.Tags, docTags)
				tagScore := float64(matches) / float64(len(req.Tags))
				finalScore = 0.6*vectorScore + 0.4*tagScore
			}
			if item, ok := toItem(r, finalScore); ok {
				candidates = append(candidates, scored{item: item, score: finalScore})
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
		if len(candidates) > req.Limit {
			candidates = candidates[:req.Limit]
		}
		items := make([]StrategyRecallItem, len(candidates))
		for i, c := range candidates {
			items[i] = c.item
		}
		return &StrategyRecallResult{Strategies: items, Count: len(items), Query: req.Query}, nil

	// ── Path 3: tags only, no query → Atlas $search full-text on tag values ───
	case len(req.Tags) > 0:
		tagQuery := strings.Join(req.Tags, " ")
		pipeline := []bson.D{
			{{Key: "$search", Value: bson.D{
				{Key: "index", Value: "memory_semantic_fulltext_index"},
				{Key: "text", Value: bson.D{
					{Key: "query", Value: tagQuery},
					{Key: "path", Value: bson.A{"content", "tags"}},
				}},
			}}},
			{{Key: "$match", Value: bson.D{{Key: "memory_type", Value: "strategy"}}}},
			{{Key: "$addFields", Value: bson.D{
				{Key: "score", Value: bson.D{{Key: "$meta", Value: "searchScore"}}},
			}}},
			{{Key: "$limit", Value: req.Limit}},
		}
		var err error
		rawResults, err = mc.Pipeline(ctx, database, "memory_semantic", pipeline)
		if err != nil {
			return nil, fmt.Errorf("strategy fulltext search failed: %w", err)
		}

	// ── Path 4: nothing provided → plain find, hit_count desc then newest ──────
	default:
		var err error
		rawResults, err = mc.FindDocuments(ctx, database, "memory_semantic",
			bson.D{{Key: "memory_type", Value: "strategy"}},
			req.Limit,
			bson.D{{Key: "hit_count", Value: -1}, {Key: "created_at", Value: -1}},
		)
		if err != nil {
			return nil, fmt.Errorf("strategy list failed: %w", err)
		}
	}

	// Paths 1, 3, 4 share this result-building step.
	items := make([]StrategyRecallItem, 0, len(rawResults))
	for _, r := range rawResults {
		score, _ := r["score"].(float64)
		if item, ok := toItem(r, score); ok {
			items = append(items, item)
		}
	}
	return &StrategyRecallResult{Strategies: items, Count: len(items), Query: req.Query}, nil
}

// ---------------------------------------------------------------------------
// Schema
// ---------------------------------------------------------------------------

type SchemaRequest struct {
	AgentID     string         `json:"agent_id"`
	TypeName    string         `json:"type_name"`
	Version     string         `json:"version,omitempty"`
	Description string         `json:"description,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"`
}

type SchemaResult struct {
	ID               string           `json:"id"`
	TypeName         string           `json:"type_name"`
	Version          string           `json:"version"`
	Action           string           `json:"action"`
	ExistingVersions []map[string]any `json:"existing_versions"`
}

func SchemaDeclare(ctx context.Context, mc *mongo.MongoClient, database string, req SchemaRequest) (*SchemaResult, error) {
	if req.TypeName == "" {
		return nil, fmt.Errorf("type_name is required")
	}
	if req.Version == "" {
		req.Version = "1.0"
	}

	// Check for existing schema versions in memory_semantic — scoped to this agent.
	existing, _ := mc.FindDocuments(ctx, database, "memory_semantic",
		bson.D{
			{Key: "agent_id", Value: req.AgentID},
			{Key: "memory_type", Value: "schema"},
			{Key: "payload.type_name", Value: req.TypeName},
		},
		20,
		bson.D{{Key: "created_at", Value: -1}},
	)

	// Flat memory_type so Atlas can filter directly; type_name lives in tags + payload.
	content := fmt.Sprintf("Schema for memory_type '%s' (v%s)", req.TypeName, req.Version)
	if req.Description != "" {
		content = req.Description
	}

	payload := map[string]any{
		"type_name": req.TypeName,
		"version":   req.Version,
		"fields":    req.Fields,
	}

	result, err := Intake(ctx, mc, database, IntakeRequest{
		Content:    content,
		AgentID:    req.AgentID,
		MemoryType: "schema",
		Importance: 0.7,
		DecayRate:  0,
		Tags:       []string{"schema", req.TypeName, "v" + req.Version},
		Payload:    payload,
	})
	if err != nil {
		return nil, fmt.Errorf("schema store failed: %w", err)
	}

	// Maintain the schema:index — fire-and-forget so a missing index never blocks a declaration.
	go maintainSchemaIndex(context.Background(), mc, database, req.AgentID, req.TypeName, result.ID)

	versions := make([]map[string]any, 0, len(existing))
	for _, doc := range existing {
		p, _ := doc["payload"].(bson.M)
		versions = append(versions, map[string]any{
			"version":     p["version"],
			"description": doc["content"],
			"created_at":  fmt.Sprint(doc["created_at"]),
			"field_count": fieldCount(p["fields"]),
		})
	}

	return &SchemaResult{
		ID:               result.ID,
		TypeName:         req.TypeName,
		Version:          req.Version,
		Action:           "stored",
		ExistingVersions: versions,
	}, nil
}

// maintainSchemaIndex keeps the schema:index document up to date whenever a
// new schema is declared. It adds the type_name to payload.schemas and appends
// a related_doc entry pointing to the new schema document.
// Run as a goroutine — failures are logged but never surface to the caller.
func maintainSchemaIndex(ctx context.Context, mc *mongo.MongoClient, database, agentID, typeName, newSchemaID string) {
	indexFilter := bson.D{
		{Key: "agent_id", Value: agentID},
		{Key: "memory_type", Value: "schema:index"},
	}

	newID, _ := bson.ObjectIDFromHex(newSchemaID)
	relDoc := bson.D{
		{Key: "id", Value: newID},
		{Key: "relation", Value: "schema"},
	}

	update := bson.D{{Key: "$addToSet", Value: bson.D{
		{Key: "payload.schemas", Value: typeName},
		{Key: "related_docs", Value: relDoc},
	}}}

	n, err := mc.UpdateOneDocument(ctx, database, "memory_semantic", indexFilter, update, false)
	if err != nil || n == 0 {
		log.Printf("[schema] maintainSchemaIndex: index update failed or no index found (type=%q id=%q): %v", typeName, newSchemaID, err)
	}
}

// ---------------------------------------------------------------------------
// ListSessions
// ---------------------------------------------------------------------------

type ListSessionsRequest struct {
	AgentID  string `json:"agent_id"`
	Username string `json:"username,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

type SessionItem struct {
	SessionID     string `json:"session_id"`
	Content       string `json:"content"`
	MemoryType    string `json:"memory_type"`
	Username      string `json:"username"`
	CreatedAt     string `json:"created_at"`
	Collection    string `json:"collection"`
	MemoryCount   int    `json:"memory_count"`
	LastUpdatedAt string `json:"last_updated_at,omitempty"`
}

type ListSessionsResult struct {
	Sessions []SessionItem `json:"sessions"`
	Count    int           `json:"count"`
}

func ListSessions(ctx context.Context, mc *mongo.MongoClient, database string, req ListSessionsRequest) (*ListSessionsResult, error) {
	if req.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if req.Limit <= 0 {
		req.Limit = 10
	}

	// Find memories with session_id set. Post-filter by "session:" prefix in Go to avoid $regex.
	filter := bson.D{
		{Key: "agent_id", Value: req.AgentID},
		{Key: "session_id", Value: bson.D{{Key: "$ne", Value: ""}}},
	}
	if req.Username != "" {
		filter = append(filter, bson.E{Key: "username", Value: req.Username})
	}

	sortBy := bson.D{{Key: "created_at", Value: -1}}

	var items []SessionItem
	seen := map[string]bool{}

	// Check both collections — session markers could be in either.
	for _, coll := range []string{"memory_episodic", "memory_semantic"} {
		docs, err := mc.FindDocuments(ctx, database, coll, filter, req.Limit, sortBy)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			sid, _ := doc["session_id"].(string)
			memType, _ := doc["memory_type"].(string)
			if sid == "" || seen[sid] || !strings.HasPrefix(memType, "session:") {
				continue
			}
			seen[sid] = true
			content, _ := doc["content"].(string)
			uname, _ := doc["username"].(string)
			items = append(items, SessionItem{
				SessionID:  sid,
				Content:    content,
				MemoryType: memType,
				Username:   uname,
				CreatedAt:  fmt.Sprint(doc["created_at"]),
				Collection: coll,
			})
		}
	}

	// Sort combined results by created_at desc (newest first) and cap.
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	if len(items) > req.Limit {
		items = items[:req.Limit]
	}

	// Enrich with per-session memory count and last updated timestamp via a single aggregation.
	if len(items) > 0 {
		sessionIDs := make(bson.A, len(items))
		for i, it := range items {
			sessionIDs[i] = it.SessionID
		}
		pipeline := []bson.D{
			{{Key: "$match", Value: bson.D{
				{Key: "agent_id", Value: req.AgentID},
				{Key: "session_id", Value: bson.D{{Key: "$in", Value: sessionIDs}}},
			}}},
			{{Key: "$group", Value: bson.D{
				{Key: "_id", Value: "$session_id"},
				{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
				{Key: "last_updated", Value: bson.D{{Key: "$max", Value: "$created_at"}}},
			}}},
		}
		if agg, err := mc.Pipeline(ctx, database, "memory_episodic", pipeline); err == nil {
			type sessionMeta struct {
				Count       int
				LastUpdated string
			}
			meta := map[string]sessionMeta{}
			for _, doc := range agg {
				sid, _ := doc["_id"].(string)
				count, _ := toInt(doc["count"])
				meta[sid] = sessionMeta{
					Count:       count,
					LastUpdated: fmt.Sprint(doc["last_updated"]),
				}
			}
			for i := range items {
				if m, ok := meta[items[i].SessionID]; ok {
					items[i].MemoryCount = m.Count
					items[i].LastUpdatedAt = m.LastUpdated
				}
			}
		}
	}

	return &ListSessionsResult{
		Sessions: items,
		Count:    len(items),
	}, nil
}
