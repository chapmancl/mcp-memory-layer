package memservice

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"gomcp/mongo"
	"gomcp/turboquant"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ---------------------------------------------------------------------------
// Shared helpers (migrated from memory/helpers.go)
// ---------------------------------------------------------------------------

func parseObjectIDs(strs []string) []bson.ObjectID {
	out := make([]bson.ObjectID, 0, len(strs))
	for _, s := range strs {
		if oid, err := bson.ObjectIDFromHex(s); err == nil {
			out = append(out, oid)
		}
	}
	return out
}

func objectIDsToStrings(ids []bson.ObjectID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.Hex()
	}
	return out
}

func mapToBsonD(m bson.M) bson.D {
	d := make(bson.D, 0, len(m))
	for k, v := range m {
		d = append(d, bson.E{Key: k, Value: v})
	}
	return d
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func bsonAToFloat64(a bson.A) []float64 {
	out := make([]float64, 0, len(a))
	for _, v := range a {
		switch f := v.(type) {
		case float64:
			out = append(out, f)
		case float32:
			out = append(out, float64(f))
		case int32:
			out = append(out, float64(f))
		case int64:
			out = append(out, float64(f))
		}
	}
	return out
}

func fieldCount(v any) int {
	switch m := v.(type) {
	case map[string]any:
		return len(m)
	case bson.M:
		return len(m)
	}
	return 0
}

// ---------------------------------------------------------------------------
// TurboQuant compression
// ---------------------------------------------------------------------------

func compressWithTQ(ctx context.Context, mc *mongo.MongoClient, database string, vector []float64) (any, any, []byte, error) {
	cfgDoc, err := mc.FindOneDocument(ctx, database, "memory_turboquant_config",
		bson.D{{Key: "active", Value: true}})
	if err != nil || cfgDoc == nil {
		return nil, nil, nil, fmt.Errorf("no active memory_turboquant_config")
	}
	seed, _ := cfgDoc["seed"].(int64)
	dims, _ := toInt(cfgDoc["dims"])
	bits, _ := toInt(cfgDoc["bits_per_dim"])
	if bits == 0 {
		bits = 3
	}
	codec, err := turboquant.NewCodec(seed, dims, bits)
	if err != nil {
		return nil, nil, nil, err
	}
	return cfgDoc, cfgDoc["_id"], codec.Encode(vector), nil
}

// ---------------------------------------------------------------------------
// Scored memory
// ---------------------------------------------------------------------------

type scoredMemory struct {
	doc         bson.M
	vectorScore float64
	finalScore  float64
	collection  string
	id          any
}

func scoreResult(doc bson.M) scoredMemory {
	score, _ := doc["score"].(float64)
	return scoredMemory{doc: doc, vectorScore: score, id: doc["_id"]}
}

func collectionsForScope(scope string) []string {
	switch scope {
	case "episodic":
		return []string{"memory_episodic"}
	case "semantic":
		return []string{"memory_semantic"}
	default:
		return []string{"memory_semantic", "memory_episodic"}
	}
}

func buildMemoryFilters(agentID, username, sessionID string, memTypes, tags, entities []string, importanceThreshold float64) any {
	// Return this agent's own memories OR any memory not marked is_isolated.
	// Documents without the field (all existing data) satisfy {$ne: true} automatically.
	agentClause := bson.A{
		bson.D{{Key: "agent_id", Value: agentID}},
		bson.D{{Key: "is_isolated", Value: bson.D{{Key: "$ne", Value: true}}}},
	}
	pairs := [][]any{{"$or", agentClause}}
	if username != "" {
		pairs = append(pairs, []any{"username", bson.D{{Key: "$in", Value: bson.A{username, "", nil}}}})
	}
	if sessionID != "" {
		pairs = append(pairs, []any{"session_id", sessionID})
	}
	if importanceThreshold > 0 {
		pairs = append(pairs, []any{"importance", bson.D{{Key: "$gte", Value: importanceThreshold}}})
	}
	if len(memTypes) > 0 {
		pairs = append(pairs, []any{"memory_type", bson.D{{Key: "$in", Value: memTypes}}})
	}
	if len(tags) > 0 {
		pairs = append(pairs, []any{"tags", bson.D{{Key: "$in", Value: tags}}})
	}
	if len(entities) > 0 {
		pairs = append(pairs, []any{"entities", bson.D{{Key: "$in", Value: entities}}})
	}
	out := make([]any, len(pairs))
	for i, p := range pairs {
		out[i] = p
	}
	return out
}

func pathsUsed(scope string, hasTypes bool) []string {
	paths := []string{"atlas_" + scope}
	if hasTypes {
		paths = append(paths, "tq_shard_scan_typed")
	} else {
		paths = append(paths, "tq_shard_scan_all")
	}
	return paths
}

func applyStrategy(ctx context.Context, mc *mongo.MongoClient, database, agentID, strategyID string, results []scoredMemory) []scoredMemory {
	// Strategies are now stored with memory_type="strategy"; name is in payload.name.
	stratDoc, err := mc.FindOneDocument(ctx, database, "memory_semantic",
		bson.D{
			{Key: "agent_id", Value: agentID},
			{Key: "memory_type", Value: "strategy"},
			{Key: "strategy_key", Value: strategyID},
		})
	if err != nil || stratDoc == nil {
		return results
	}
	_ = stratDoc
	return results
}

// toStringSlice converts a bson.A or []any of strings to []string.
func toStringSlice(v any) []string {
	switch a := v.(type) {
	case bson.A:
		out := make([]string, 0, len(a))
		for _, item := range a {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(a))
		for _, item := range a {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return a
	}
	return nil
}

// tagOverlapCount returns the number of query tags found in docTags.
func tagOverlapCount(queryTags, docTags []string) int {
	docSet := make(map[string]struct{}, len(docTags))
	for _, t := range docTags {
		docSet[t] = struct{}{}
	}
	count := 0
	for _, t := range queryTags {
		if _, ok := docSet[t]; ok {
			count++
		}
	}
	return count
}

func dotProduct(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var sum float64
	for i := 0; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

// ---------------------------------------------------------------------------
// Schema validation
// ---------------------------------------------------------------------------

// validatePayloadAgainstSchema looks up the declared schema for the given memory_type
// and checks that required payload fields are present. Returns a list of warning strings —
// never returns an error so validation never blocks a write.
//
// Field declarations in the schema's payload.fields map support two formats:
//
//	{"field_name": {"required": true, "type": "string"}}  — full declaration
//	{"field_name": "string"}                               — shorthand (type-only, not required)
func validatePayloadAgainstSchema(ctx context.Context, mc *mongo.MongoClient, database, agentID, memoryType, schemaVersion string, payload map[string]any) []string {
	schemaDoc, err := mc.FindOneDocument(ctx, database, "memory_semantic", bson.D{
		{Key: "agent_id", Value: agentID},
		{Key: "memory_type", Value: "schema"},
		{Key: "payload.type_name", Value: memoryType},
	})
	if err != nil || schemaDoc == nil {
		return nil // no schema declared — skip validation
	}

	sPayload, _ := schemaDoc["payload"].(bson.M)
	if sPayload == nil {
		return nil
	}
	fields, _ := sPayload["fields"].(bson.M)
	if fields == nil {
		return nil
	}

	// Optionally filter by declared version if the schema doc has a version field.
	if declaredVersion, ok := sPayload["version"].(string); ok && declaredVersion != "" && schemaVersion != "" {
		if declaredVersion != schemaVersion {
			return []string{fmt.Sprintf("schema version mismatch: declared %q but latest schema is %q", schemaVersion, declaredVersion)}
		}
	}

	var warnings []string
	for fieldName, fieldDef := range fields {
		required := false
		switch fd := fieldDef.(type) {
		case bson.M:
			if r, ok := fd["required"].(bool); ok {
				required = r
			}
		}
		if required {
			if _, exists := payload[fieldName]; !exists {
				warnings = append(warnings, fmt.Sprintf("required payload field %q is missing (schema: %s v%s)", fieldName, memoryType, schemaVersion))
			}
		}
	}
	return warnings
}

// ---------------------------------------------------------------------------
// Shard cache (identical logic from memory/helpers.go)
// ---------------------------------------------------------------------------

var shardCache sync.Map

type cachedShard struct {
	codec     *turboquant.Codec
	vectors   [][]float64
	ids       []any
	updatedAt time.Time
}

// EvictShard removes a shard from the in-process cache.
func EvictShard(shardKey string) {
	shardCache.Delete(shardKey)
}

var shardFilter = func(shardKey string) bson.D {
	return bson.D{{Key: "_id", Value: shardKey}}
}

func loadShardDoc(ctx context.Context, mc *mongo.MongoClient, database, shardKey string) (*cachedShard, error) {
	doc, err := mc.FindOneDocument(ctx, database, "memory_index_shards", shardFilter(shardKey))
	if err != nil {
		return nil, fmt.Errorf("loadShardDoc %q: %w", shardKey, err)
	}
	if doc == nil {
		return nil, nil
	}

	tqConfigID := doc["tq_config_id"]
	cfgDoc, err := mc.FindOneDocument(ctx, database, "memory_turboquant_config",
		bson.D{{Key: "_id", Value: tqConfigID}})
	if err != nil || cfgDoc == nil {
		return nil, fmt.Errorf("loadShardDoc: memory_turboquant_config not found for shard %q", shardKey)
	}

	seed, _ := cfgDoc["seed"].(int64)
	dims, _ := toInt(cfgDoc["dims"])
	bits, _ := toInt(cfgDoc["bits_per_dim"])
	if bits == 0 {
		bits = 3
	}
	codec, err := turboquant.NewCodec(seed, dims, bits)
	if err != nil {
		return nil, fmt.Errorf("loadShardDoc: codec: %w", err)
	}

	compressedRaw, _ := doc["compressed_posting_list"].(bson.Binary)
	compressed := compressedRaw.Data
	memberIDsRaw, _ := doc["member_ids"].(bson.A)

	stride := codec.CompressedSize()
	var vectors [][]float64
	var ids []any
	if stride > 0 && len(compressed) >= stride {
		for offset := 0; offset+stride <= len(compressed); offset += stride {
			v, err := codec.Decode(compressed[offset : offset+stride])
			if err == nil {
				vectors = append(vectors, v)
				idx := len(vectors) - 1
				if idx < len(memberIDsRaw) {
					ids = append(ids, memberIDsRaw[idx])
				} else {
					ids = append(ids, nil)
				}
			}
		}
	}

	var updatedAt time.Time
	if dt, ok := doc["updated_at"].(bson.DateTime); ok {
		updatedAt = dt.Time()
	}

	cs := &cachedShard{codec: codec, vectors: vectors, ids: ids, updatedAt: updatedAt}
	shardCache.Store(shardKey, cs)
	return cs, nil
}

func getOrLoadShard(ctx context.Context, mc *mongo.MongoClient, database, shardKey string) (*cachedShard, error) {
	tsDoc, err := mc.FindOneProjected(ctx, database, "memory_index_shards",
		shardFilter(shardKey),
		bson.D{{Key: "updated_at", Value: 1}},
	)
	if err != nil {
		return nil, fmt.Errorf("getOrLoadShard timestamp check %q: %w", shardKey, err)
	}
	if tsDoc == nil {
		shardCache.Delete(shardKey)
		return nil, nil
	}

	var mongoUpdatedAt time.Time
	if dt, ok := tsDoc["updated_at"].(bson.DateTime); ok {
		mongoUpdatedAt = dt.Time()
	}

	if v, ok := shardCache.Load(shardKey); ok {
		cs := v.(*cachedShard)
		if !cs.updatedAt.Before(mongoUpdatedAt) {
			return cs, nil
		}
	}

	return loadShardDoc(ctx, mc, database, shardKey)
}

func runShardScan(ctx context.Context, mc *mongo.MongoClient, database, shardKey string, queryVec []float64, limit int) ([]scoredMemory, error) {
	shard, err := getOrLoadShard(ctx, mc, database, shardKey)
	if err != nil || shard == nil || len(shard.vectors) == 0 {
		return nil, err
	}
	type hit struct {
		score float64
		id    any
	}
	hits := make([]hit, len(shard.vectors))
	for i, v := range shard.vectors {
		hits[i] = hit{score: dotProduct(queryVec, v), id: shard.ids[i]}
	}
	for i := 0; i < len(hits)-1 && i < limit; i++ {
		for j := i + 1; j < len(hits); j++ {
			if hits[j].score > hits[i].score {
				hits[i], hits[j] = hits[j], hits[i]
			}
		}
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]scoredMemory, len(hits))
	for i, h := range hits {
		out[i] = scoredMemory{
			doc:         bson.M{"_id": h.id},
			vectorScore: h.score,
			id:          h.id,
			collection:  "shard",
		}
	}

	// Hydrate shard results with full documents from MongoDB.
	hydrateShardResults(ctx, mc, database, out)

	return out, nil
}

// Ensure imports are used.
var _ = strings.SplitN

// hydrateShardResults fetches the full documents for shard scan hits so that
// content, payload, tags, etc. are populated in the recall response.
func hydrateShardResults(ctx context.Context, mc *mongo.MongoClient, database string, results []scoredMemory) {
	if len(results) == 0 {
		return
	}

	ids := make(bson.A, 0, len(results))
	for _, r := range results {
		if r.id != nil {
			ids = append(ids, r.id)
		}
	}
	if len(ids) == 0 {
		return
	}

	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}

	// Build a map of id → full doc from both collections.
	docMap := map[string]bson.M{}
	collMap := map[string]string{}
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, err := mc.FindDocuments(ctx, database, coll, filter, 0, nil)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			key := fmt.Sprint(doc["_id"])
			docMap[key] = doc
			collMap[key] = coll
		}
	}

	// Replace stub docs with full docs, preserving the shard vector score.
	for i := range results {
		key := fmt.Sprint(results[i].id)
		if full, ok := docMap[key]; ok {
			results[i].doc = full
			results[i].collection = collMap[key]
		}
	}
}

// ---------------------------------------------------------------------------
// Auto-link — build memory graph automatically on intake
// ---------------------------------------------------------------------------

const (
	autoLinkThreshold = 0.75 // cosine similarity minimum
	autoLinkMax       = 3    // max links per new memory
)

// autoLinkMemory runs a vector search against existing memories for this agent,
// and bidirectionally links the new doc to any with similarity > threshold.
// Called fire-and-forget after Intake.
func autoLinkMemory(ctx context.Context, mc *mongo.MongoClient, database, collection, agentID string, docID any, vector []float64) {
	// Search the agent's semantic memories for similar vectors.
	filters := []any{[]any{"agent_id", agentID}}
	results, err := mc.VectorSearch(ctx, database, "memory_semantic",
		"memory_semantic_vector_index", vector, filters, 10, 100, nil)
	if err != nil || len(results) == 0 {
		return
	}

	var linkedIDs bson.A
	for _, r := range results {
		rid := r["_id"]
		// Don't self-link.
		if fmt.Sprint(rid) == fmt.Sprint(docID) {
			continue
		}
		score, _ := r["score"].(float64)
		if score < autoLinkThreshold {
			continue
		}
		linkedIDs = append(linkedIDs, rid)
		if len(linkedIDs) >= autoLinkMax {
			break
		}
	}

	if len(linkedIDs) == 0 {
		return
	}

	// Forward link: set related_docs on the new doc.
	relDocs := make(bson.A, 0, len(linkedIDs))
	for _, lid := range linkedIDs {
		relDocs = append(relDocs, bson.D{
			{Key: "id", Value: lid},
			{Key: "relation", Value: "auto_similar"},
		})
	}
	forwardUpdate := bson.D{{Key: "$set", Value: bson.D{
		{Key: "related_docs", Value: relDocs},
	}}}
	_, _ = mc.UpdateOneDocument(ctx, database, collection,
		bson.D{{Key: "_id", Value: docID}}, forwardUpdate, false)

	// Back link: push this doc into each matched doc's related_docs.
	backLink := bson.D{
		{Key: "id", Value: docID},
		{Key: "relation", Value: "auto_similar"},
	}
	backUpdate := bson.D{{Key: "$addToSet", Value: bson.D{
		{Key: "related_docs", Value: backLink},
	}}}
	for _, lid := range linkedIDs {
		// Try both collections — the matched doc could be in either.
		for _, coll := range []string{"memory_semantic", "memory_episodic"} {
			_, _ = mc.UpdateOneDocument(ctx, database, coll,
				bson.D{{Key: "_id", Value: lid}}, backUpdate, false)
		}
	}
}

// ---------------------------------------------------------------------------
// Graph expansion — one-hop neighbor fetch on recall
// ---------------------------------------------------------------------------

// expandGraph collects related_docs IDs from recall results, fetches those
// neighbors, and returns them. The caller merges/deduplicates.
func expandGraph(ctx context.Context, mc *mongo.MongoClient, database string, results []scoredMemory, seen map[string]bool) []scoredMemory {
	// Collect all related IDs not already in the result set.
	var neighborIDs bson.A
	for _, sm := range results {
		rels, _ := sm.doc["related_docs"].(bson.A)
		for _, rel := range rels {
			var relID any
			switch r := rel.(type) {
			case bson.M:
				relID = r["id"]
			case bson.D:
				for _, e := range r {
					if e.Key == "id" {
						relID = e.Value
						break
					}
				}
			}
			if relID != nil && !seen[fmt.Sprint(relID)] {
				neighborIDs = append(neighborIDs, relID)
				seen[fmt.Sprint(relID)] = true
			}
		}
	}

	if len(neighborIDs) == 0 {
		return nil
	}

	filter := bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: neighborIDs}}}}
	var neighbors []scoredMemory
	for _, coll := range []string{"memory_semantic", "memory_episodic"} {
		docs, err := mc.FindDocuments(ctx, database, coll, filter, 0, nil)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			neighbors = append(neighbors, scoredMemory{
				doc:         doc,
				vectorScore: 0, // no vector score for graph neighbors
				finalScore:  0, // will be scored by caller
				collection:  coll,
				id:          doc["_id"],
			})
		}
	}
	return neighbors
}

// ---------------------------------------------------------------------------
// Incremental shard append — called fire-and-forget after Intake/Merge
// ---------------------------------------------------------------------------

// appendToShard adds a single compressed vector + document ID to the shard
// for the given shardKey. If the shard document doesn't exist yet, it creates
// one. The shard cache is evicted so the next scan reloads from MongoDB.
func appendToShard(ctx context.Context, mc *mongo.MongoClient, database, shardKey string, docID any, tqConfigID any, tqBytes []byte) {
	if len(tqBytes) == 0 || shardKey == "" {
		return
	}

	// Read existing shard (if any).
	existing, _ := mc.FindOneDocument(ctx, database, "memory_index_shards", shardFilter(shardKey))

	now := bson.NewDateTimeFromTime(time.Now().UTC())

	if existing == nil {
		// Create a new shard document with this single vector.
		parts := strings.SplitN(shardKey, "|", 2)
		memType, agentID := "", ""
		if len(parts) == 2 {
			memType, agentID = parts[0], parts[1]
		}
		shardDoc := bson.D{
			{Key: "_id", Value: shardKey},
			{Key: "memory_type", Value: memType},
			{Key: "agent_id", Value: agentID},
			{Key: "tq_config_id", Value: tqConfigID},
			{Key: "compressed_posting_list", Value: bson.Binary{Subtype: 0x00, Data: tqBytes}},
			{Key: "member_ids", Value: bson.A{docID}},
			{Key: "member_count", Value: 1},
			{Key: "updated_at", Value: now},
		}
		_ = mc.ReplaceDocument(ctx, database, "memory_index_shards",
			shardFilter(shardKey), shardDoc)
	} else {
		// Append to existing shard: concat bytes and push member ID.
		existingBin, _ := existing["compressed_posting_list"].(bson.Binary)
		newPacked := append(existingBin.Data, tqBytes...)

		existingIDs, _ := existing["member_ids"].(bson.A)
		newIDs := append(existingIDs, docID)

		update := bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "compressed_posting_list", Value: bson.Binary{Subtype: 0x00, Data: newPacked}},
				{Key: "member_ids", Value: newIDs},
				{Key: "member_count", Value: len(newIDs)},
				{Key: "updated_at", Value: now},
			}},
		}
		_, _ = mc.UpdateOneDocument(ctx, database, "memory_index_shards",
			shardFilter(shardKey), update, false)
	}

	// Evict from cache so next scan picks up the new data.
	EvictShard(shardKey)
}

// shardKeysForAgent returns all shard_keys in memory_index_shards that
// belong to the given agent_id. Used by Recall when no memory_types are
// specified, so the shard scan can cover all of the agent's shards.
func shardKeysForAgent(ctx context.Context, mc *mongo.MongoClient, database, agentID string) []string {
	filter := bson.D{{Key: "agent_id", Value: agentID}}
	docs, err := mc.FindDocuments(ctx, database, "memory_index_shards", filter, 0, nil)
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(docs))
	for _, doc := range docs {
		if sk, ok := doc["_id"].(string); ok {
			keys = append(keys, sk)
		}
	}
	return keys
}

// shardKeysForShared returns all shard_keys in memory_index_shards that hold
// shared memories (agent_id == "shared"). Used by Recall alongside the
// agent's own shards so cross-agent shared memories are included.
func shardKeysForShared(ctx context.Context, mc *mongo.MongoClient, database string) []string {
	filter := bson.D{{Key: "agent_id", Value: "shared"}}
	docs, err := mc.FindDocuments(ctx, database, "memory_index_shards", filter, 0, nil)
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(docs))
	for _, doc := range docs {
		if sk, ok := doc["_id"].(string); ok {
			keys = append(keys, sk)
		}
	}
	return keys
}
