package mongo

import (
	"context"
	"fmt"
	"strings"

	"gomcp/config"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoClient wraps the official MongoDB driver client and exposes
// typed query methods used by tool handlers.
type MongoClient struct {
	client   *mongo.Client
	cfg      *config.Settings
	embedder Embedder // set via SetEmbedder after construction
}

// NewMongoClient creates and connects a MongoClient using settings.
// URI is assembled as: mongodb+srv://{username}:{password}@{host}/
// When IsLocal=true, credentials come from MONGO_USERNAME / MONGO_PASSWORD / MONGO_URL env vars.
// When IsLocal=false, credentials are fetched from AWS Secrets Manager (stub).
//
// This client is the **config client** — it stays permanently connected to the
// mcp_config cluster and is used for auth (agent_identities), endpoint discovery,
// and any tools whose endpoint is on the same cluster (e.g. memory).
func NewMongoClient(cfg *config.Settings) (*MongoClient, error) {
	uri, err := buildMongoURI(cfg)
	if err != nil {
		return nil, err
	}

	clientOpts := options.Client().ApplyURI(uri)
	client, err := mongo.Connect(clientOpts)
	if err != nil {
		return nil, fmt.Errorf("NewMongoClient: connect failed: %w", err)
	}

	if err := client.Ping(context.Background(), nil); err != nil {
		return nil, fmt.Errorf("NewMongoClient: ping failed: %w", err)
	}

	return &MongoClient{client: client, cfg: cfg}, nil
}

// NewToolClient creates a MongoClient connected to the endpoint's data cluster.
// If moduleURL is empty (endpoint lives on the same cluster as mcp_config),
// returns the config client unchanged — no second connection is created.
//
// When moduleURL is non-empty, a new driver connection is established to that
// cluster. The returned client shares the config client's embedder but has its
// own connection pool pointed at the endpoint's Atlas cluster.
//
// Callers must Disconnect the returned client when done ONLY if it differs from
// the config client. Use IsShared() or a simple pointer comparison to decide.
func NewToolClient(configMC *MongoClient, moduleURL string) (*MongoClient, error) {
	if moduleURL == "" {
		return configMC, nil
	}

	// If moduleURL is a bare hostname (no scheme), assemble a full URI
	// using the config client's credentials.
	uri := moduleURL
	if !strings.HasPrefix(uri, "mongodb://") && !strings.HasPrefix(uri, "mongodb+srv://") {
		cfg := configMC.cfg
		if cfg.MongoUsername == "" || cfg.MongoPassword == "" {
			return nil, fmt.Errorf("NewToolClient: moduleURL %q has no scheme and no credentials available to build URI", moduleURL)
		}
		uri = fmt.Sprintf("mongodb+srv://%s:%s@%s/", cfg.MongoUsername, cfg.MongoPassword, moduleURL)
	}

	// Connect to the endpoint-specific cluster.
	clientOpts := options.Client().ApplyURI(uri)
	client, err := mongo.Connect(clientOpts)
	if err != nil {
		return nil, fmt.Errorf("NewToolClient: connect failed: %w", err)
	}

	if err := client.Ping(context.Background(), nil); err != nil {
		return nil, fmt.Errorf("NewToolClient: ping failed: %w", err)
	}

	tc := &MongoClient{
		client:   client,
		cfg:      configMC.cfg,
		embedder: configMC.embedder,
	}
	return tc, nil
}

// buildMongoURI assembles the mongodb+srv connection string from settings.
// Local path: reads MONGO_USERNAME, MONGO_PASSWORD, MONGO_URL (host only).
// Non-local path: fetches credentials from AWS Secrets Manager (stub).
func buildMongoURI(cfg *config.Settings) (string, error) {
	if cfg.IsLocal {
		if cfg.MongoHost == "" {
			return "", fmt.Errorf("buildMongoURI: MONGO_URL (host) is not set")
		}
		if cfg.MongoUsername == "" || cfg.MongoPassword == "" {
			return "", fmt.Errorf("buildMongoURI: MONGO_USERNAME and MONGO_PASSWORD must be set")
		}
		return fmt.Sprintf("mongodb+srv://%s:%s@%s/",
			cfg.MongoUsername, cfg.MongoPassword, cfg.MongoHost), nil
	}

	// Non-local: fetch credentials from AWS Secrets Manager.
	creds, err := fetchAWSCredentials(context.Background(), cfg.MongoCreds)
	if err != nil {
		return "", fmt.Errorf("buildMongoURI: %w", err)
	}

	// Populate VoyageAPIKey back into cfg so the embed provider can read it
	// directly without going through environment variables.
	cfg.VoyageAPIKey = creds.VoyageAPIKey

	// If the secret contains a full URI, use it directly.
	// Otherwise assemble one from username + password + hostname.
	uri := creds.MongoURI
	if !strings.HasPrefix(uri, "mongodb") {
		if creds.Username == "" || creds.Password == "" {
			return "", fmt.Errorf("buildMongoURI: secret uri is not a full connection string and username/password are missing")
		}
		uri = fmt.Sprintf("mongodb+srv://%s:%s@%s/", creds.Username, creds.Password, uri)
	}

	return uri, nil
}

// Disconnect closes the underlying MongoDB connection.
func (mc *MongoClient) Disconnect(ctx context.Context) error {
	return mc.client.Disconnect(ctx)
}

// Database returns a handle to the named database.
func (mc *MongoClient) Database(name string) *mongo.Database {
	return mc.client.Database(name)
}

// ---------------------------------------------------------------------------
// Internal helpers shared by all pipeline-based methods.
// ---------------------------------------------------------------------------

// runPipeline executes a BSON aggregation pipeline on database.collection and
// collects all results into []bson.M. Used by every search method so that
// cursor handling, error wrapping, and decoding live in one place.
func (mc *MongoClient) runPipeline(
	ctx context.Context,
	database, collection string,
	pipeline mongo.Pipeline,
) ([]bson.M, error) {
	coll := mc.client.Database(database).Collection(collection)
	cursor, err := coll.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("aggregate: %w", err)
	}
	defer cursor.Close(ctx)

	var results []bson.M
	if err := cursor.All(ctx, &results); err != nil {
		return nil, fmt.Errorf("cursor.All: %w", err)
	}
	return results, nil
}

// buildProjectionStage returns a $project stage document, or nil when projection is empty.
func buildProjectionStage(projection map[string]int) bson.D {
	if len(projection) == 0 {
		return nil
	}
	doc := make(bson.D, 0, len(projection))
	for k, v := range projection {
		doc = append(doc, bson.E{Key: k, Value: v})
	}
	return doc
}

// buildFiltersDoc converts the [][]any filter format used by handlers into a
// bson.D $and expression. Each inner slice must be [field, value].
// Returns nil when filters is nil/empty.
func buildFiltersDoc(filters any) bson.D {
	pairs, ok := filters.([]any)
	if !ok || len(pairs) == 0 {
		return nil
	}
	var clauses bson.A
	for _, raw := range pairs {
		pair, ok := raw.([]any)
		if !ok || len(pair) != 2 {
			continue
		}
		field, ok := pair[0].(string)
		if !ok {
			continue
		}
		clauses = append(clauses, bson.D{{Key: field, Value: pair[1]}})
	}
	if len(clauses) == 0 {
		return nil
	}
	return bson.D{{Key: "$and", Value: clauses}}
}

// ---------------------------------------------------------------------------
// VectorSearch — Atlas $vectorSearch
// ---------------------------------------------------------------------------

// VectorSearch performs an Atlas $vectorSearch aggregation.
// vector is the pre-computed query embedding.
// filters is an optional [][]any of [field, value] pairs applied as vectorSearch filter.
func (mc *MongoClient) VectorSearch(
	ctx context.Context,
	database, collection, index string,
	vector []float64,
	filters any,
	limit, numCandidates int,
	projection map[string]int,
) ([]bson.M, error) {
	vsDoc := bson.D{
		{Key: "index", Value: index},
		{Key: "path", Value: "embedding"},
		{Key: "queryVector", Value: vector},
		{Key: "numCandidates", Value: numCandidates},
		{Key: "limit", Value: limit},
	}
	if f := buildFiltersDoc(filters); f != nil {
		vsDoc = append(vsDoc, bson.E{Key: "filter", Value: f})
	}

	pipeline := mongo.Pipeline{
		{{Key: "$vectorSearch", Value: vsDoc}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "score", Value: bson.D{{Key: "$meta", Value: "vectorSearchScore"}}},
		}}},
	}
	if proj := buildProjectionStage(projection); proj != nil {
		pipeline = append(pipeline, bson.D{{Key: "$project", Value: proj}})
	}

	results, err := mc.runPipeline(ctx, database, collection, pipeline)
	if err != nil {
		return nil, fmt.Errorf("VectorSearch: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// TextSearch — Atlas $search (full-text)
// ---------------------------------------------------------------------------

// TextSearch performs an Atlas $search aggregation using a text index.
func (mc *MongoClient) TextSearch(
	ctx context.Context,
	database, collection, index, queryText string,
	limit int,
	projection map[string]int,
) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$search", Value: bson.D{
			{Key: "index", Value: index},
			{Key: "text", Value: bson.D{
				{Key: "query", Value: queryText},
				{Key: "path", Value: bson.D{{Key: "wildcard", Value: "*"}}},
			}},
		}}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "score", Value: bson.D{{Key: "$meta", Value: "searchScore"}}},
		}}},
		{{Key: "$limit", Value: limit}},
	}
	if proj := buildProjectionStage(projection); proj != nil {
		pipeline = append(pipeline, bson.D{{Key: "$project", Value: proj}})
	}

	results, err := mc.runPipeline(ctx, database, collection, pipeline)
	if err != nil {
		return nil, fmt.Errorf("TextSearch: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// GeospatialSearch — $geoNear
// ---------------------------------------------------------------------------

// GeospatialSearch performs a $geoNear aggregation.
// maxDist and minDist are optional (nil = no bound).
// filters is an optional [][]any of [field, value] pairs applied as a $match after geoNear.
func (mc *MongoClient) GeospatialSearch(
	ctx context.Context,
	database, collection, locationField string,
	longitude, latitude float64,
	maxDist, minDist *float64,
	filters any,
	limit int,
	projection map[string]int,
) ([]bson.M, error) {
	geoNear := bson.D{
		{Key: "near", Value: bson.D{
			{Key: "type", Value: "Point"},
			{Key: "coordinates", Value: bson.A{longitude, latitude}},
		}},
		{Key: "distanceField", Value: "dist.calculated"},
		{Key: "spherical", Value: true},
		{Key: "key", Value: locationField},
	}
	if maxDist != nil {
		geoNear = append(geoNear, bson.E{Key: "maxDistance", Value: *maxDist})
	}
	if minDist != nil && *minDist > 0 {
		geoNear = append(geoNear, bson.E{Key: "minDistance", Value: *minDist})
	}

	pipeline := mongo.Pipeline{
		{{Key: "$geoNear", Value: geoNear}},
		{{Key: "$limit", Value: limit}},
	}
	if f := buildFiltersDoc(filters); f != nil {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: f}})
	}
	if proj := buildProjectionStage(projection); proj != nil {
		pipeline = append(pipeline, bson.D{{Key: "$project", Value: proj}})
	}

	results, err := mc.runPipeline(ctx, database, collection, pipeline)
	if err != nil {
		return nil, fmt.Errorf("GeospatialSearch: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// GetUniqueValues — $group distinct
// ---------------------------------------------------------------------------

// GetUniqueValues returns distinct non-null values for field in the collection,
// sorted ascending.
func (mc *MongoClient) GetUniqueValues(
	ctx context.Context,
	database, collection, field string,
) ([]bson.M, error) {
	fieldRef := "$" + field
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: field, Value: bson.D{{Key: "$exists", Value: true}, {Key: "$ne", Value: nil}}}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: fieldRef},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "value", Value: "$_id"},
			{Key: "count", Value: 1},
		}}},
	}

	results, err := mc.runPipeline(ctx, database, collection, pipeline)
	if err != nil {
		return nil, fmt.Errorf("GetUniqueValues: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// GetCollectionInfo — stats + indexes + schema sample
// ---------------------------------------------------------------------------

// GetCollectionInfo returns document count, size, index details (standard and
// search), and a merged schema inferred from a sample of up to 20 documents.
// The output format matches the Python MongoMCP get_collection_info shape.
func (mc *MongoClient) GetCollectionInfo(
	ctx context.Context,
	database, collection string,
) (bson.M, error) {
	db := mc.client.Database(database)
	coll := db.Collection(collection)

	// Document count.
	count, err := coll.EstimatedDocumentCount(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetCollectionInfo count: %w", err)
	}

	// Collection size via collStats aggregate.
	var sizeBytes int64
	statsPipeline := mongo.Pipeline{
		{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}},
	}
	statsCursor, err := coll.Aggregate(ctx, statsPipeline)
	if err == nil {
		defer statsCursor.Close(ctx)
		if statsCursor.Next(ctx) {
			var statsDoc bson.M
			if err := statsCursor.Decode(&statsDoc); err == nil {
				if ss, ok := statsDoc["storageStats"].(bson.M); ok {
					switch v := ss["size"].(type) {
					case int32:
						sizeBytes = int64(v)
					case int64:
						sizeBytes = v
					case float64:
						sizeBytes = int64(v)
					}
				}
			}
		}
	}

	// Standard indexes with key and type details.
	idxCursor, err := coll.Indexes().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetCollectionInfo indexes: %w", err)
	}
	var rawIndexes []bson.M
	if err := idxCursor.All(ctx, &rawIndexes); err != nil {
		return nil, fmt.Errorf("GetCollectionInfo indexes cursor: %w", err)
	}
	indexes := make([]bson.M, 0, len(rawIndexes))
	for _, idx := range rawIndexes {
		idxType := "standard"
		if t, ok := idx["type"].(string); ok {
			idxType = t
		}
		indexes = append(indexes, bson.M{
			"name": idx["name"],
			"key":  idx["key"],
			"type": idxType,
		})
	}

	// Atlas Search indexes (vector + text).
	var searchIndexes []bson.M
	siCursor, err := coll.SearchIndexes().List(ctx, nil)
	if err == nil {
		defer siCursor.Close(ctx)
		for siCursor.Next(ctx) {
			var sidx bson.M
			if err := siCursor.Decode(&sidx); err == nil {
				// Clean up verbose fields for readability, matching Python behaviour.
				delete(sidx, "statusDetail")
				delete(sidx, "latestDefinitionVersion")
				searchIndexes = append(searchIndexes, sidx)
			}
		}
	}

	// Schema sample: union of top-level field names across 20 docs.
	samplePipeline := mongo.Pipeline{
		{{Key: "$sample", Value: bson.D{{Key: "size", Value: 20}}}},
	}
	samples, err := mc.runPipeline(ctx, database, collection, samplePipeline)
	if err != nil {
		return nil, fmt.Errorf("GetCollectionInfo sample: %w", err)
	}
	fieldSet := map[string]struct{}{}
	for _, doc := range samples {
		for k := range doc {
			fieldSet[k] = struct{}{}
		}
	}
	fields := make([]string, 0, len(fieldSet))
	for k := range fieldSet {
		fields = append(fields, k)
	}

	result := bson.M{
		"collection":     collection,
		"document_count": count,
		"size_bytes":     sizeBytes,
		"indexes":        indexes,
		"sample_fields":  fields,
		"sample_size":    len(samples),
	}
	if len(searchIndexes) > 0 {
		result["search_indexes"] = searchIndexes
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// AggPipeline — arbitrary user-supplied pipeline
// ---------------------------------------------------------------------------

// AggPipeline executes an arbitrary aggregation pipeline.
// If limit is non-nil and the last stage is not already $limit, appends one.
func (mc *MongoClient) AggPipeline(
	ctx context.Context,
	database, collection string,
	pipeline []bson.Raw,
	limit *int,
) ([]bson.M, error) {
	// Convert []bson.Raw to mongo.Pipeline ([]bson.D via Raw passthrough).
	p := make(mongo.Pipeline, len(pipeline))
	for i, stage := range pipeline {
		var d bson.D
		if err := bson.Unmarshal(stage, &d); err != nil {
			return nil, fmt.Errorf("AggPipeline: stage %d unmarshal: %w", i, err)
		}
		p[i] = d
	}

	// Append $limit if requested and not already the last stage.
	if limit != nil && *limit > 0 {
		needsLimit := true
		if len(p) > 0 {
			last := p[len(p)-1]
			if len(last) > 0 && last[0].Key == "$limit" {
				needsLimit = false
			}
		}
		if needsLimit {
			p = append(p, bson.D{{Key: "$limit", Value: *limit}})
		}
	}

	results, err := mc.runPipeline(ctx, database, collection, p)
	if err != nil {
		return nil, fmt.Errorf("AggPipeline: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// UpsertDocument — findOneAndUpdate with upsert
// ---------------------------------------------------------------------------

// UpsertDocument performs a findOneAndUpdate with upsert=true.
// Returns the _id of the upserted or matched document.
func (mc *MongoClient) UpsertDocument(
	ctx context.Context,
	database, collection string,
	filter, update bson.Raw,
) (any, error) {
	coll := mc.client.Database(database).Collection(collection)

	opts := options.FindOneAndUpdate().
		SetUpsert(true).
		SetReturnDocument(options.After)

	var result bson.M
	err := coll.FindOneAndUpdate(ctx, filter, update, opts).Decode(&result)
	if err != nil {
		return nil, fmt.Errorf("UpsertDocument: %w", err)
	}
	return result["_id"], nil
}

// ---------------------------------------------------------------------------
// InsertDocument — plain insertOne used by memory layer
// ---------------------------------------------------------------------------

// InsertDocument inserts a single document and returns the new _id.
func (mc *MongoClient) InsertDocument(
	ctx context.Context,
	database, collection string,
	doc bson.D,
) (any, error) {
	coll := mc.client.Database(database).Collection(collection)
	res, err := coll.InsertOne(ctx, doc)
	if err != nil {
		return nil, fmt.Errorf("InsertDocument: %w", err)
	}
	return res.InsertedID, nil
}

// ---------------------------------------------------------------------------
// UpdateManyDocuments — used by memory reflect for bulk curation
// ---------------------------------------------------------------------------

// UpdateOneDocument applies an update to the first document matching filter.
// Returns the count of modified documents (0 or 1).
func (mc *MongoClient) UpdateOneDocument(
	ctx context.Context,
	database, collection string,
	filter, update bson.D,
	upsert bool,
) (int64, error) {
	coll := mc.client.Database(database).Collection(collection)
	opts := options.UpdateOne().SetUpsert(upsert)
	res, err := coll.UpdateOne(ctx, filter, update, opts)
	if err != nil {
		return 0, fmt.Errorf("UpdateOneDocument: %w", err)
	}
	return res.ModifiedCount + res.UpsertedCount, nil
}

// UpdateManyDocuments applies update to all documents matching filter.
// Returns the count of modified documents.
func (mc *MongoClient) UpdateManyDocuments(
	ctx context.Context,
	database, collection string,
	filter, update bson.D,
) (int64, error) {
	coll := mc.client.Database(database).Collection(collection)
	res, err := coll.UpdateMany(ctx, filter, update)
	if err != nil {
		return 0, fmt.Errorf("UpdateManyDocuments: %w", err)
	}
	return res.ModifiedCount, nil
}

// ---------------------------------------------------------------------------
// DeleteManyDocuments — used by memory reflect delete operation
// ---------------------------------------------------------------------------

// DeleteManyDocuments removes all documents matching filter.
// Returns the count of deleted documents.
func (mc *MongoClient) DeleteManyDocuments(
	ctx context.Context,
	database, collection string,
	filter bson.D,
) (int64, error) {
	coll := mc.client.Database(database).Collection(collection)
	res, err := coll.DeleteMany(ctx, filter)
	if err != nil {
		return 0, fmt.Errorf("DeleteManyDocuments: %w", err)
	}
	return res.DeletedCount, nil
}

// ---------------------------------------------------------------------------
// FindDocuments — generic find with filter and options, used by memory layer
// ---------------------------------------------------------------------------

// FindDocuments runs a find query with an optional limit and sort.
func (mc *MongoClient) FindDocuments(
	ctx context.Context,
	database, collection string,
	filter bson.D,
	limit int,
	sort bson.D,
) ([]bson.M, error) {
	coll := mc.client.Database(database).Collection(collection)

	opts := options.Find()
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	if len(sort) > 0 {
		opts.SetSort(sort)
	}

	cursor, err := coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("FindDocuments: %w", err)
	}
	defer cursor.Close(ctx)

	var results []bson.M
	if err := cursor.All(ctx, &results); err != nil {
		return nil, fmt.Errorf("FindDocuments cursor: %w", err)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// FindOneDocument — used by memory layer for shard lookup, schema check, etc.
// ---------------------------------------------------------------------------

// FindOneDocument returns the first document matching filter, or
// (nil, nil) when no document is found.
func (mc *MongoClient) FindOneDocument(
	ctx context.Context,
	database, collection string,
	filter bson.D,
) (bson.M, error) {
	coll := mc.client.Database(database).Collection(collection)
	var result bson.M
	err := coll.FindOne(ctx, filter).Decode(&result)
	if err == mongo.ErrNoDocuments {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("FindOneDocument: %w", err)
	}
	return result, nil
}

// FindOneProjected fetches a single document returning only the specified fields.
// projection is a bson.D of field→1/0 inclusion/exclusion pairs.
// Returns (nil, nil) when no document matches.
func (mc *MongoClient) FindOneProjected(
	ctx context.Context,
	database, collection string,
	filter bson.D,
	projection bson.D,
) (bson.M, error) {
	coll := mc.client.Database(database).Collection(collection)
	opts := options.FindOne().SetProjection(projection)
	var result bson.M
	err := coll.FindOne(ctx, filter, opts).Decode(&result)
	if err == mongo.ErrNoDocuments {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("FindOneProjected: %w", err)
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// ReplaceDocument — used by memory shard rebuild to overwrite shard docs
// ---------------------------------------------------------------------------

// ReplaceDocument replaces a single document matching filter with replacement,
// upserting if not found.
func (mc *MongoClient) ReplaceDocument(
	ctx context.Context,
	database, collection string,
	filter bson.D,
	replacement bson.D,
) error {
	coll := mc.client.Database(database).Collection(collection)
	opts := options.Replace().SetUpsert(true)
	_, err := coll.ReplaceOne(ctx, filter, replacement, opts)
	if err != nil {
		return fmt.Errorf("ReplaceDocument: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// ListCollectionNames — used by GetCollectionInfo when collection is ""
// ---------------------------------------------------------------------------

// ListCollectionNames returns all user collection names in a database,
// excluding system collections (names starting with "system.").
func (mc *MongoClient) ListCollectionNames(ctx context.Context, database string) ([]string, error) {
	all, err := mc.client.Database(database).ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return nil, fmt.Errorf("ListCollectionNames: %w", err)
	}
	names := make([]string, 0, len(all))
	for _, n := range all {
		if !strings.HasPrefix(n, "system.") {
			names = append(names, n)
		}
	}
	return names, nil
}

// ---------------------------------------------------------------------------
// GenerateEmbedding — pluggable embedding provider
// ---------------------------------------------------------------------------

// GenerateEmbedding generates a query embedding for text.
// Delegates to the embed.Provider configured via EMBED_PROVIDER env var.
func (mc *MongoClient) GenerateEmbedding(ctx context.Context, text string) ([]float64, error) {
	if mc.embedder == nil {
		return nil, fmt.Errorf("GenerateEmbedding: no embedder configured (set EMBED_PROVIDER)")
	}
	v, err := mc.embedder.Embed(ctx, text)
	if err != nil {
		return nil, fmt.Errorf("GenerateEmbedding: %w", err)
	}
	return v, nil
}

// GenerateDocumentEmbedding generates a document embedding for text.
// If the configured embedder supports asymmetric document embedding
// (i.e. implements DocumentEmbedder), that path is used; otherwise
// falls back to the standard Embed call.
func (mc *MongoClient) GenerateDocumentEmbedding(ctx context.Context, text string) ([]float64, error) {
	if mc.embedder == nil {
		return nil, fmt.Errorf("GenerateDocumentEmbedding: no embedder configured (set EMBED_PROVIDER)")
	}
	if de, ok := mc.embedder.(DocumentEmbedder); ok {
		v, err := de.EmbedDocument(ctx, text)
		if err != nil {
			return nil, fmt.Errorf("GenerateDocumentEmbedding: %w", err)
		}
		return v, nil
	}
	// Fallback: provider does not distinguish query vs document.
	v, err := mc.embedder.Embed(ctx, text)
	if err != nil {
		return nil, fmt.Errorf("GenerateDocumentEmbedding: %w", err)
	}
	return v, nil
}

// SetEmbedder wires an embed.Embedder into the client after construction.
// Called from main after the provider is initialised.
func (mc *MongoClient) SetEmbedder(e Embedder) {
	mc.embedder = e
}

// ---------------------------------------------------------------------------
// Pipeline — run an arbitrary aggregation pipeline
// ---------------------------------------------------------------------------

// Pipeline runs an aggregation pipeline specified as []bson.D stages.
// This avoids callers needing to import the mongo driver package directly.
func (mc *MongoClient) Pipeline(ctx context.Context, database, collection string, pipeline []bson.D) ([]bson.M, error) {
	results, err := mc.runPipeline(ctx, database, collection, mongo.Pipeline(pipeline))
	if err != nil {
		return nil, fmt.Errorf("Pipeline: %w", err)
	}
	return results, nil
}

// Embedder is a minimal interface satisfied by embed.Provider so that the
// mongo package does not import the embed package (avoiding a cycle).
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float64, error)
	Dims() int
}

// DocumentEmbedder is an optional extension of Embedder for providers that
// support asymmetric retrieval (separate query vs document embeddings).
// voyageAIProvider implements this; other providers fall back to Embed.
type DocumentEmbedder interface {
	EmbedDocument(ctx context.Context, text string) ([]float64, error)
}

// embedder field is declared in the MongoClient struct above.

// ---------------------------------------------------------------------------
// IncrementAccessCount — called by memory_recall after returning results
// ---------------------------------------------------------------------------

// IncrementAccessCount bumps last_accessed and access_count on a memory document.
func (mc *MongoClient) IncrementAccessCount(ctx context.Context, database, collection string, id any) error {
	coll := mc.client.Database(database).Collection(collection)
	update := bson.D{
		{Key: "$currentDate", Value: bson.D{{Key: "last_accessed", Value: true}}},
		{Key: "$inc", Value: bson.D{{Key: "access_count", Value: 1}}},
	}
	_, err := coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, update)
	return err
}
