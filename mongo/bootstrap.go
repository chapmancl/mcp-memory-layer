package mongo

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// bootstrapIndexFile mirrors the JSON schema of configs/atlas_indexes.json.
type bootstrapIndexFile struct {
	Indexes               []bootstrapSearchIndex  `json:"indexes"`
	SuggestedRegularIndex []bootstrapRegularIndex `json:"suggested_regular_indexes"`
}

type bootstrapSearchIndex struct {
	TargetCollection string         `json:"_target_collection"` // "db.collection"
	IndexName        string         `json:"index_name"`
	Type             string         `json:"type"` // "vectorSearch" or "search"
	Definition       map[string]any `json:"definition"`
}

type bootstrapRegularIndex struct {
	Collection string         `json:"collection"` // "db.collection"
	Keys       map[string]int `json:"keys"`
	Options    map[string]any `json:"options,omitempty"`
}

// BootstrapCollectionsAndIndexes reads atlas_indexes.json and ensures all
// referenced collections and indexes exist. Collections are created if absent.
// Regular indexes are created if no matching index exists. Search/vector
// indexes are created via the Atlas Search Index API if absent.
//
// This is idempotent — safe to run on every startup.
func (mc *MongoClient) BootstrapCollectionsAndIndexes(ctx context.Context, configPath string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("bootstrap: read %q: %w", configPath, err)
	}

	var file bootstrapIndexFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("bootstrap: decode %q: %w", configPath, err)
	}

	// Collect all unique db.collection pairs from both sections.
	targets := map[string]struct{}{}
	for _, idx := range file.Indexes {
		targets[idx.TargetCollection] = struct{}{}
	}
	for _, idx := range file.SuggestedRegularIndex {
		targets[idx.Collection] = struct{}{}
	}

	// Ensure collections exist.
	for target := range targets {
		dbName, collName, ok := splitDBCollection(target)
		if !ok {
			log.Printf("[bootstrap] skipping invalid target %q", target)
			continue
		}
		if err := ensureCollection(ctx, mc.client, dbName, collName); err != nil {
			log.Printf("[bootstrap] warning: ensure collection %s.%s: %v", dbName, collName, err)
		}
	}

	// Create regular indexes.
	for _, ri := range file.SuggestedRegularIndex {
		dbName, collName, ok := splitDBCollection(ri.Collection)
		if !ok {
			continue
		}
		if err := ensureRegularIndex(ctx, mc.client, dbName, collName, ri); err != nil {
			log.Printf("[bootstrap] warning: regular index on %s.%s: %v", dbName, collName, err)
		}
	}

	// Create search / vector search indexes.
	for _, si := range file.Indexes {
		dbName, collName, ok := splitDBCollection(si.TargetCollection)
		if !ok {
			continue
		}
		if err := ensureSearchIndex(ctx, mc.client, dbName, collName, si); err != nil {
			log.Printf("[bootstrap] warning: search index %q on %s.%s: %v", si.IndexName, dbName, collName, err)
		}
	}

	// Seed TurboQuant config if not present.
	if err := seedTurboQuantConfig(ctx, mc.client, "mcp_config"); err != nil {
		log.Printf("[bootstrap] warning: TQ config seed: %v", err)
	}

	return nil
}

// splitDBCollection parses "database.collection" into its parts.
func splitDBCollection(s string) (db, coll string, ok bool) {
	parts := strings.SplitN(s, ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// ensureCollection creates the collection if it does not already exist.
func ensureCollection(ctx context.Context, client *mongo.Client, dbName, collName string) error {
	db := client.Database(dbName)
	names, err := db.ListCollectionNames(ctx, bson.M{"name": collName})
	if err != nil {
		return fmt.Errorf("list collections: %w", err)
	}
	for _, n := range names {
		if n == collName {
			return nil // already exists
		}
	}
	if err := db.CreateCollection(ctx, collName); err != nil {
		return fmt.Errorf("create collection: %w", err)
	}
	log.Printf("[bootstrap] created collection %s.%s", dbName, collName)
	return nil
}

// ensureRegularIndex creates a standard index if no existing index has the
// same key pattern.
func ensureRegularIndex(ctx context.Context, client *mongo.Client, dbName, collName string, ri bootstrapRegularIndex) error {
	coll := client.Database(dbName).Collection(collName)

	// Build the key document.
	keys := bson.D{}
	for k, v := range ri.Keys {
		keys = append(keys, bson.E{Key: k, Value: v})
	}

	// Check if an index with this key pattern already exists.
	cursor, err := coll.Indexes().List(ctx)
	if err != nil {
		return fmt.Errorf("list indexes: %w", err)
	}
	var existing []bson.M
	if err := cursor.All(ctx, &existing); err != nil {
		return fmt.Errorf("decode indexes: %w", err)
	}
	targetKeyJSON := keyPatternJSON(ri.Keys)
	for _, idx := range existing {
		if keyDoc, ok := idx["key"]; ok {
			if existingJSON := bsonKeyJSON(keyDoc); existingJSON == targetKeyJSON {
				return nil // index with matching keys already exists
			}
		}
	}

	// Create the index.
	idxModel := mongo.IndexModel{Keys: keys}

	isUnique, _ := ri.Options["unique"].(bool)
	if isUnique {
		idxModel.Options = options.Index().SetUnique(true)
	}

	name, err := coll.Indexes().CreateOne(ctx, idxModel)
	if err != nil {
		return fmt.Errorf("create index: %w", err)
	}
	log.Printf("[bootstrap] created regular index %q on %s.%s", name, dbName, collName)
	return nil
}

// ensureSearchIndex creates an Atlas Search or Vector Search index if one
// with the same name does not already exist.
func ensureSearchIndex(ctx context.Context, client *mongo.Client, dbName, collName string, si bootstrapSearchIndex) error {
	coll := client.Database(dbName).Collection(collName)

	// Check if the search index already exists by name.
	cursor, err := coll.SearchIndexes().List(ctx, nil)
	if err == nil {
		defer cursor.Close(ctx)
		for cursor.Next(ctx) {
			var doc bson.M
			if err := cursor.Decode(&doc); err == nil {
				if name, ok := doc["name"].(string); ok && name == si.IndexName {
					return nil // already exists
				}
			}
		}
	}

	// Marshal definition to bson.
	defBytes, err := bson.MarshalExtJSON(si.Definition, false, false)
	if err != nil {
		return fmt.Errorf("marshal definition: %w", err)
	}
	var defDoc bson.D
	if err := bson.UnmarshalExtJSON(defBytes, false, &defDoc); err != nil {
		return fmt.Errorf("unmarshal definition to bson: %w", err)
	}

	// Build search index model.
	model := mongo.SearchIndexModel{
		Definition: defDoc,
		Options:    options.SearchIndexes().SetName(si.IndexName).SetType(si.Type),
	}

	name, err := coll.SearchIndexes().CreateOne(ctx, model)
	if err != nil {
		return fmt.Errorf("create search index: %w", err)
	}
	log.Printf("[bootstrap] created search index %q (type=%s) on %s.%s", name, si.Type, dbName, collName)
	return nil
}

// keyPatternJSON returns a deterministic JSON string for an index key map.
func keyPatternJSON(keys map[string]int) string {
	b, _ := json.Marshal(keys)
	return string(b)
}

// bsonKeyJSON converts a BSON index key document to a comparable JSON string.
func bsonKeyJSON(v any) string {
	switch m := v.(type) {
	case bson.M:
		norm := make(map[string]int, len(m))
		for k, val := range m {
			switch n := val.(type) {
			case int32:
				norm[k] = int(n)
			case int64:
				norm[k] = int(n)
			case float64:
				norm[k] = int(n)
			}
		}
		b, _ := json.Marshal(norm)
		return string(b)
	}
	return ""
}

// seedTurboQuantConfig inserts the default TurboQuant config document into
// memory_turboquant_config if no active config exists. This is required for
// shard compression/decompression to work.
func seedTurboQuantConfig(ctx context.Context, client *mongo.Client, dbName string) error {
	coll := client.Database(dbName).Collection("memory_turboquant_config")

	// Check if an active config already exists.
	count, err := coll.CountDocuments(ctx, bson.D{{Key: "active", Value: true}})
	if err != nil {
		return fmt.Errorf("check existing TQ config: %w", err)
	}
	if count > 0 {
		return nil // already seeded
	}

	// Read the seed config from the configs directory.
	data, err := os.ReadFile("configs/turboquant_config.json")
	if err != nil {
		return fmt.Errorf("read turboquant_config.json: %w", err)
	}

	var doc bson.M
	if err := bson.UnmarshalExtJSON(data, false, &doc); err != nil {
		return fmt.Errorf("decode turboquant_config.json: %w", err)
	}

	// Remove non-data fields.
	delete(doc, "_comment")
	delete(doc, "_notes")

	_, err = coll.InsertOne(ctx, doc)
	if err != nil {
		return fmt.Errorf("insert TQ config: %w", err)
	}
	log.Printf("[bootstrap] seeded memory_turboquant_config with seed=%v dims=%v bits=%v", doc["seed"], doc["dims"], doc["bits_per_dim"])
	return nil
}
