//go:build memonly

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
	_ = godotenv.Load()

	cfg := config.LoadSettings()

	log.Printf("[main:memonly] starting port=%s", cfg.ServerPort)

	// Connect to MongoDB.
	mc, err := mongo.NewMongoClient(cfg)
	if err != nil {
		log.Fatalf("[main:memonly] MongoDB connect failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mc.Disconnect(ctx)
	}()

	// Initialise embedding provider.
	embedProvider, err := embed.New(cfg)
	if err != nil {
		log.Fatalf("[main:memonly] embed provider init failed: %v", err)
	}
	mc.SetEmbedder(embedProvider)
	log.Printf("[main:memonly] embed provider: %s dims=%d", embedProvider.Info(), embedProvider.Dims())

	// Bootstrap memory collections & indexes if enabled.
	ctx := context.Background()
	if cfg.AutoCreateIndexes {
		if err := mc.BootstrapCollectionsAndIndexes(ctx, "configs/atlas_indexes.json"); err != nil {
			log.Printf("[main:memonly] bootstrap warning: %v", err)
		}
	}

	// Load memory endpoint config from local file.
	memCfg, err := mongo.LoadEndpointConfigFromFile("configs/memory_endpoint.json")
	if err != nil {
		log.Fatalf("[main:memonly] load memory config failed: %v", err)
	}
	log.Printf("[main:memonly] loaded memory endpoint (%d tools)", len(memCfg.Tools))

	// Load memory instructions for MCP initialize response.
	var memInstructions string
	if instrBytes, err := os.ReadFile("configs/memory_instructions.md"); err != nil {
		log.Printf("[main:memonly] warning: could not read memory_instructions.md: %v", err)
	} else {
		memInstructions = string(instrBytes)
	}

	// Create MCP server (memory only).
	mcpSrv := mcpserver.NewMCPServer(
		memCfg.ModuleInfo.Title,
		"1.0.0",
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithRecovery(),
		mcpserver.WithInstructions(memInstructions),
	)

	memTools := tools.BuildMCPTools(memCfg, mc)
	mcpSrv.SetTools(memTools...)
	log.Printf("[main:memonly] registered %d memory MCP tools", len(memTools))

	// Streamable HTTP transport.
	mcpPath := "/memory/mcp"
	httpSrv := mcpserver.NewStreamableHTTPServer(mcpSrv,
		mcpserver.WithHTTPContextFunc(auth.MCPContextFunc(mc)),
		mcpserver.WithEndpointPath(mcpPath),
		mcpserver.WithHeartbeatInterval(30*time.Second),
	)

	// Route mux.
	mux := http.NewServeMux()
	mux.Handle(mcpPath, httpSrv)
	api.RegisterMemoryRoutes(mux, mc, cfg, memCfg)

	srv := &http.Server{
		Addr:         ":" + cfg.ServerPort,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		log.Printf("[main:memonly] listening on :%s (memory MCP at %s)", cfg.ServerPort, mcpPath)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[main:memonly] serve error: %v", err)
		}
	}()

	<-stop
	log.Println("[main:memonly] shutting down...")

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	log.Println("[main:memonly] stopped")
}
