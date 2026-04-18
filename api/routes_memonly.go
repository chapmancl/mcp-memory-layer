//go:build memonly

package api

import (
	"encoding/json"
	"net/http"

	"gomcp/auth"
	"gomcp/config"
	"gomcp/memservice"
	"gomcp/mongo"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// RegisterMemoryRoutes attaches only the memory-related REST routes.
// Used by the memonly build which has no generic MCP endpoint.
func RegisterMemoryRoutes(
	mux *http.ServeMux,
	mc *mongo.MongoClient,
	cfg *config.Settings,
	memCfg *mongo.EndpointConfig,
) {
	// Discovery: single memory endpoint.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]string{{
			"name":    "memory",
			"mcp_url": "/memory/mcp",
		}})
	})

	// Health check.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "ok", "version": Version})
	})

	// memory/llm_tools
	mux.Handle("GET /memory/llm_tools", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmTools := buildLLMTools(memCfg)
		resp := map[string]any{
			"tools": llmTools,
			"count": len(llmTools),
		}
		if memCfg.ModuleInfo.AgentPrompt != "" {
			resp["agent_prompt"] = memCfg.ModuleInfo.AgentPrompt
		}
		writeJSON(w, resp)
	})))

	// memory/collection_info
	mux.Handle("GET /memory/collection_info", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		memDB := memCfg.ModuleInfo.Database
		names, err := mc.ListCollectionNames(r.Context(), memDB)
		if err != nil {
			http.Error(w, "failed to list memory collections: "+err.Error(), http.StatusInternalServerError)
			return
		}
		collections := map[string]any{}
		for _, n := range names {
			collections[n] = bson.M{}
		}
		writeJSON(w, map[string]any{
			"toolname":    "memory",
			"description": memCfg.ModuleInfo.Description,
			"mongodb": map[string]any{
				"database":    memDB,
				"collections": collections,
			},
		})
	})))

	// REST memory endpoints.
	db := memCfg.ModuleInfo.Database

	mux.Handle("POST /memory/intake", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.IntakeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Intake(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/recall", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.RecallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Recall(r.Context(), mc, db, req, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/shard_scan", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.ShardScanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.ShardScan(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/reflect", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.ReflectRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Reflect(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/schema", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.SchemaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.SchemaDeclare(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/strategy/store", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.StrategyStoreRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.StrategyStore(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/strategy/recall", auth.RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.StrategyRecallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.StrategyRecall(r.Context(), mc, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))
}
