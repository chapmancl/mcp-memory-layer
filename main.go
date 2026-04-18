//go:build !memonly

package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gomcp/api"
	"gomcp/auth"
	"gomcp/config"
	"gomcp/embed"
	_ "gomcp/memory"
	"gomcp/mongo"
	"gomcp/tools"

	"github.com/joho/godotenv"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

func main() {
	// Load .env file if present. Silently ignored in production where
	// environment variables are injected by the container runtime.
	_ = godotenv.Load()

	cfg := config.LoadSettings()

	log.Printf("[main] starting endpoint=%q port=%s local=%v",
		cfg.EndpointName, cfg.ServerPort, cfg.IsLocal)

	// Connect to MongoDB (config cluster — mcp_config, auth, memory).
	mc, err := mongo.NewMongoClient(cfg)
	if err != nil {
		log.Fatalf("[main] MongoDB connect failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := mc.Disconnect(ctx); err != nil {
			log.Printf("[main] disconnect error: %v", err)
		}
	}()

	// Initialise embedding provider (EMBED_PROVIDER env var, default: mock).
	embedProvider, err := embed.New(cfg)
	if err != nil {
		log.Fatalf("[main] embed provider init failed: %v", err)
	}
	mc.SetEmbedder(embedProvider)
	log.Printf("[main] embed provider: %s dims=%d", embedProvider.Info(), embedProvider.Dims())

	// Bootstrap memory collections & indexes if enabled.
	ctx := context.Background()
	if cfg.AutoCreateIndexes {
		if err := mc.BootstrapCollectionsAndIndexes(ctx, "configs/atlas_indexes.json"); err != nil {
			log.Printf("[main] bootstrap warning: %v", err)
		}
	}

	// Load endpoint config from mcp_config.mcp_tools.
	epCfg, err := mongo.LoadEndpointConfig(ctx, mc, cfg.EndpointName)
	if err != nil {
		log.Fatalf("[main] LoadEndpointConfig failed: %v", err)
	}
	log.Printf("[main] loaded endpoint %q (%d tools)", epCfg.Name, len(epCfg.Tools))

	// Always load memory endpoint from local config file.
	memCfg, err := mongo.LoadEndpointConfigFromFile("configs/memory_endpoint.json")
	if err != nil {
		log.Fatalf("[main] load memory config from file failed: %v", err)
	}
	log.Printf("[main] loaded memory endpoint from file (%d tools)", len(memCfg.Tools))

	// Connect to the endpoint's data cluster (may be the same as the config
	// cluster when module_info.url is empty — in that case toolMC == mc).
	toolMC, err := mongo.NewToolClient(mc, epCfg.ModuleInfo.URL)
	if err != nil {
		log.Fatalf("[main] tool client connect failed: %v", err)
	}
	if toolMC != mc {
		log.Printf("[main] tool client connected to endpoint cluster: %s", epCfg.ModuleInfo.URL)
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := toolMC.Disconnect(ctx); err != nil {
				log.Printf("[main] tool client disconnect error: %v", err)
			}
		}()
	}

	// Create MCP server.
	mcpSrv := mcpserver.NewMCPServer(
		epCfg.ModuleInfo.Title,
		"1.0.0",
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithRecovery(),
	)

	// Register tools from MongoDB config.
	serverTools := tools.BuildMCPTools(epCfg, toolMC)
	mcpSrv.SetTools(serverTools...)
	log.Printf("[main] registered %d MCP tools", len(serverTools))

	// Load memory instructions for MCP initialize response.
	// Belt-and-suspenders with the memory_get_instructions tool — clients that
	// surface initialize.instructions receive them automatically at connect time.
	var memInstructions string
	if instrBytes, err := os.ReadFile("configs/memory_instructions.md"); err != nil {
		log.Printf("[main] warning: could not read memory_instructions.md: %v", err)
	} else {
		memInstructions = string(instrBytes)
	}

	// Create memory MCP server (always loaded alongside primary).
	memMCPSrv := mcpserver.NewMCPServer(
		memCfg.ModuleInfo.Title,
		"1.0.0",
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithRecovery(),
		mcpserver.WithInstructions(memInstructions),
	)

	// Memory lives on the config cluster — use mc directly.
	memTools := tools.BuildMCPTools(memCfg, mc)
	memMCPSrv.SetTools(memTools...)
	log.Printf("[main] registered %d memory MCP tools", len(memTools))

	// Create memory Streamable HTTP transport.
	memMcpPath := "/memory/mcp"
	memHttpSrv := mcpserver.NewStreamableHTTPServer(memMCPSrv,
		mcpserver.WithHTTPContextFunc(auth.MCPContextFunc(mc)),
		mcpserver.WithEndpointPath(memMcpPath),
		mcpserver.WithHeartbeatInterval(30*time.Second),
	)

	// Create Streamable HTTP transport.
	mcpPath := "/" + cfg.EndpointName + "/mcp"
	httpSrv := mcpserver.NewStreamableHTTPServer(mcpSrv,
		mcpserver.WithHTTPContextFunc(auth.MCPContextFunc(mc)),
		mcpserver.WithEndpointPath(mcpPath),
		mcpserver.WithHeartbeatInterval(30*time.Second),
	)

	// Route mux: MCP endpoints + REST management routes.
	mux := http.NewServeMux()
	mux.Handle(mcpPath, httpSrv)
	mux.Handle(memMcpPath, memHttpSrv)
	api.RegisterRoutes(mux, mc, toolMC, mcpSrv, cfg, epCfg, memCfg)

	srv := &http.Server{
		Addr:         ":" + cfg.ServerPort,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // SSE streams must not timeout
		IdleTimeout:  120 * time.Second,
	}

	// Graceful shutdown on SIGINT/SIGTERM.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Printf("[main] listening on :%s (MCP at %s, memory at %s)", cfg.ServerPort, mcpPath, memMcpPath)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[main] serve error: %v", err)
		}
	}()

	<-stop
	log.Println("[main] shutting down...")

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("[main] shutdown error: %v", err)
	}
	log.Println("[main] stopped")
}
