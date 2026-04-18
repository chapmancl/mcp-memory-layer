// Package embed provides a pluggable embedding provider interface.
// Select the backend via EMBED_PROVIDER env var (default: "bedrock").
// The Embedder interface is also declared in mongo.Embedder to avoid
// import cycles — both declare the same two-method shape.
package embed

import (
	"context"
	"fmt"
	"os"

	"gomcp/config"
)

// Provider generates vector embeddings for text strings.
type Provider interface {
	// Embed returns a float64 vector for the given text.
	Embed(ctx context.Context, text string) ([]float64, error)
	// Dims returns the fixed output dimension of this provider.
	Dims() int
	// Info returns a human-readable description of the provider and model(s) in use.
	Info() string
}

// New returns the Provider configured by the EMBED_PROVIDER environment variable.
//
//	bedrock   — Amazon Bedrock Titan Embeddings v2 (1024 dims)
//	openai    — OpenAI text-embedding-3-large (3072 dims)
//	ollama    — Ollama local endpoint, model from OLLAMA_MODEL (768 dims default)
//	voyageai  — VoyageAI via Atlas API key (cfg.VoyageAPIKey / VOYAGEAI_API_KEY)
//	mock      — Returns a zero vector; used in tests and local dev without a real model.
func New(cfg *config.Settings) (Provider, error) {
	kind := os.Getenv("EMBED_PROVIDER")
	if kind == "" {
		kind = "voyageai"
	}
	switch kind {
	case "bedrock":
		return newBedrockProvider()
	case "openai":
		return newOpenAIProvider()
	case "ollama":
		return newOllamaProvider()
	case "voyageai":
		return newVoyageAIProvider(cfg.VoyageAPIKey)
	case "mock":
		return &mockProvider{dims: 1024}, nil
	default:
		return nil, fmt.Errorf("embed: unknown EMBED_PROVIDER %q", kind)
	}
}
