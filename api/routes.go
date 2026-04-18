//go:build !memonly

package api

import (
	"encoding/json"
	"log"
	"net/http"

	"gomcp/auth"
	"gomcp/config"
	"gomcp/memservice"
	"gomcp/mongo"
	"gomcp/tools"

	mcpserver "github.com/mark3labs/mcp-go/server"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// RegisterRoutes attaches all REST management routes to mux.
// The MCP Streamable HTTP handler is registered separately in main.
//
// configMC is the config-cluster client (mcp_config, auth, memory).
// toolMC is the endpoint-cluster client for data tools (may == configMC).
func RegisterRoutes(
	mux *http.ServeMux,
	configMC *mongo.MongoClient,
	toolMC *mongo.MongoClient,
	mcpSrv *mcpserver.MCPServer,
	cfg *config.Settings,
	epCfg *mongo.EndpointConfig,
	memCfg *mongo.EndpointConfig,
) {
	ep := cfg.EndpointName

	// Discovery: list active endpoints.
	// When running locally, return only the single configured endpoint
	// (skip the MongoDB query for all active endpoints).
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			Name   string `json:"name"`
			McpURL string `json:"mcp_url"`
		}
		var names []string
		if cfg.IsLocal {
			names = []string{ep, "memory"}
		} else {
			var err error
			names, err = mongo.GetActiveEndpointNames(r.Context(), configMC)
			if err != nil {
				http.Error(w, "failed to list endpoints: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		entries := make([]entry, len(names))
		for i, n := range names {
			entries[i] = entry{Name: n, McpURL: "/" + n + "/mcp"}
		}
		writeJSON(w, entries)
	})

	// Health check (unauthenticated).
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "ok", "version": Version})
	})
	mux.HandleFunc("GET /"+ep+"/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "ok", "version": Version, "endpoint": ep})
	})

	// Tool reload: re-reads config from MongoDB and replaces the tool set.
	mux.Handle("GET /"+ep+"/reset", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newCfg, err := mongo.LoadEndpointConfig(r.Context(), configMC, ep)
		if err != nil {
			http.Error(w, "reload failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		newTools := tools.BuildMCPTools(newCfg, toolMC)
		mcpSrv.SetTools(newTools...)
		log.Printf("[api] /reset: loaded %d tools for endpoint %q", len(newTools), ep)
		writeJSON(w, map[string]any{
			"endpoint":    ep,
			"tools_count": len(newTools),
		})
	})))

	// llm_tools: returns Bedrock toolSpec JSON for all tools in this endpoint.
	mux.Handle("GET /"+ep+"/llm_tools", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		freshCfg, err := mongo.LoadEndpointConfig(r.Context(), configMC, ep)
		if err != nil {
			http.Error(w, "load config failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		llmTools := buildLLMTools(freshCfg)
		resp := map[string]any{
			"tools": llmTools,
			"count": len(llmTools),
		}
		if freshCfg.ModuleInfo.AgentPrompt != "" {
			resp["agent_prompt"] = freshCfg.ModuleInfo.AgentPrompt
		}
		writeJSON(w, resp)
	})))

	// memory/llm_tools: returns Bedrock toolSpec JSON for memory tools (loaded from file).
	mux.Handle("GET /memory/llm_tools", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	// memory/collection_info: returns top-level structure with collection names only (no detailed stats).
	mux.Handle("GET /memory/collection_info", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		memDB := memCfg.ModuleInfo.Database
		names, err := configMC.ListCollectionNames(r.Context(), memDB)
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

	// tools_config: returns active endpoint names and their tool names.
	mux.Handle("GET /tools_config", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var names []string
		if cfg.IsLocal {
			names = []string{ep, "memory"}
		} else {
			var err error
			names, err = mongo.GetActiveEndpointNames(r.Context(), configMC)
			if err != nil {
				http.Error(w, "failed to list endpoints: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		toolNames := make([]string, len(epCfg.Tools))
		for i, t := range epCfg.Tools {
			toolNames[i] = t.ToolName
		}
		writeJSON(w, map[string]any{
			"tool_name":        ep,
			"available_tools":  names,
			"endpoint_tools":   toolNames,
		})
	})))

	// collection_info: returns schema, indexes, and sample fields for every
	// pinned collection across the endpoint's tools. Format matches the Python
	// MongoMCP get_collection_info structure with a collections map.
	mux.Handle("GET /"+ep+"/collection_info", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		collections := map[string]bson.M{}
		seen := map[string]struct{}{}
		for _, t := range epCfg.Tools {
			c := t.Collection
			if c == "" {
				continue
			}
			if _, ok := seen[c]; ok {
				continue
			}
			seen[c] = struct{}{}
			info, err := toolMC.GetCollectionInfo(r.Context(), epCfg.ModuleInfo.Database, c)
			if err != nil {
				http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
				return
			}
			collections[c] = info
		}
		writeJSON(w, map[string]any{
			"toolname":    ep,
			"description": epCfg.ModuleInfo.Description,
			"mongodb": map[string]any{
				"database":    epCfg.ModuleInfo.Database,
				"collections": collections,
			},
		})
	})))


	// -----------------------------------------------------------------
	// REST memory endpoints — mirror the MCP memory tools via memservice.
	// All routes require Bearer auth. Memory lives on the config cluster,
	// so these use configMC for both auth and data operations.
	// -----------------------------------------------------------------
	db := memCfg.ModuleInfo.Database

	mux.Handle("POST /memory/intake", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.IntakeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Intake(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/recall", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.RecallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Recall(r.Context(), configMC, db, req, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/shard_scan", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.ShardScanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.ShardScan(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/reflect", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.ReflectRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.Reflect(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/schema", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.SchemaRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.SchemaDeclare(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/strategy/store", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.StrategyStoreRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.StrategyStore(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))

	mux.Handle("POST /memory/strategy/recall", auth.RequireAuth(configMC, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memservice.StrategyRecallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		result, err := memservice.StrategyRecall(r.Context(), configMC, db, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, result)
	})))
}
