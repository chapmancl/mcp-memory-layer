package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"time"
)

// ---------------------------------------------------------------------------
// OpenAI — text-embedding-3-large (3072 dims)
// ---------------------------------------------------------------------------

type openAIProvider struct {
	apiKey string
	model  string
	dims   int
	client *http.Client
}

func newOpenAIProvider() (Provider, error) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("embed/openai: OPENAI_API_KEY is not set")
	}
	model := os.Getenv("OPENAI_EMBED_MODEL")
	if model == "" {
		model = "text-embedding-3-large"
	}
	dims := 3072
	if model == "text-embedding-3-small" {
		dims = 1536
	}
	return &openAIProvider{
		apiKey: key,
		model:  model,
		dims:   dims,
		client: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (p *openAIProvider) Dims() int { return p.dims }
func (p *openAIProvider) Info() string { return "openai model=" + p.model }

func (p *openAIProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	body, _ := json.Marshal(map[string]any{
		"input": text,
		"model": p.model,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.openai.com/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed/openai: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed/openai: request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embed/openai: HTTP %d", resp.StatusCode)
	}

	var result struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("embed/openai: decode: %w", err)
	}
	if len(result.Data) == 0 {
		return nil, fmt.Errorf("embed/openai: empty response")
	}
	return result.Data[0].Embedding, nil
}

// ---------------------------------------------------------------------------
// Ollama — local HTTP endpoint
// ---------------------------------------------------------------------------

type ollamaProvider struct {
	endpoint string
	model    string
	dims     int
	client   *http.Client
}

func newOllamaProvider() (Provider, error) {
	endpoint := os.Getenv("OLLAMA_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://localhost:11434"
	}
	model := os.Getenv("OLLAMA_MODEL")
	if model == "" {
		model = "nomic-embed-text"
	}
	return &ollamaProvider{
		endpoint: endpoint,
		model:    model,
		dims:     768,
		client:   &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (p *ollamaProvider) Dims() int { return p.dims }
func (p *ollamaProvider) Info() string { return "ollama model=" + p.model }

func (p *ollamaProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	body, _ := json.Marshal(map[string]string{
		"model":  p.model,
		"prompt": text,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.endpoint+"/api/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed/ollama: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed/ollama: request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embed/ollama: HTTP %d", resp.StatusCode)
	}

	var result struct {
		Embedding []float64 `json:"embedding"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("embed/ollama: decode: %w", err)
	}
	return result.Embedding, nil
}

// ---------------------------------------------------------------------------
// VoyageAI — via MongoDB Atlas Embedding API
// ---------------------------------------------------------------------------
// Configure via env vars:
//
//	VOYAGEAI_API_KEY       — Atlas-provided VoyageAI API key (required)
//	VOYAGEAI_QUERY_MODEL   — model for query embeddings (default: voyage-4-lite)
//	VOYAGEAI_DOC_MODEL     — model for document embeddings (default: voyage-4)
//	VOYAGEAI_DIMS          — output dimension 256|512|1024|2048 (default: 1024)

type voyageAIProvider struct {
	apiKey     string
	queryModel string
	docModel   string
	outputDim  int
	client     *http.Client
}

func newVoyageAIProvider(apiKey string) (Provider, error) {
	if apiKey == "" {
		apiKey = os.Getenv("VOYAGEAI_API_KEY")
	}
	if apiKey == "" {
		return nil, fmt.Errorf("embed/voyageai: VoyageAI API key is not set (VOYAGEAI_API_KEY or Secrets Manager)")
	}

	queryModel := os.Getenv("VOYAGEAI_QUERY_MODEL")
	if queryModel == "" {
		queryModel = "voyage-4-lite"
	}

	docModel := os.Getenv("VOYAGEAI_DOC_MODEL")
	if docModel == "" {
		docModel = "voyage-4"
	}

	dims := 1024
	if d := os.Getenv("VOYAGEAI_DIMS"); d != "" {
		switch d {
		case "256":
			dims = 256
		case "512":
			dims = 512
		case "2048":
			dims = 2048
		default:
			dims = 1024
		}
	}

	return &voyageAIProvider{
		apiKey:     apiKey,
		queryModel: queryModel,
		docModel:   docModel,
		outputDim:  dims,
		client:     &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (p *voyageAIProvider) Dims() int { return p.outputDim }
func (p *voyageAIProvider) Info() string {
	return "voyageai doc=" + p.docModel + " query=" + p.queryModel
}

// Embed generates a query embedding using the query model (input_type: "query").
func (p *voyageAIProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	return p.embedWithType(ctx, text, p.queryModel, "query")
}

// EmbedDocument generates a document embedding using the document model (input_type: "document").
// Call this when storing content rather than searching.
func (p *voyageAIProvider) EmbedDocument(ctx context.Context, text string) ([]float64, error) {
	return p.embedWithType(ctx, text, p.docModel, "document")
}

func (p *voyageAIProvider) embedWithType(ctx context.Context, text, model, inputType string) ([]float64, error) {
	payload := map[string]any{
		"input":      []string{text},
		"model":      model,
		"input_type": inputType,
	}
	if p.outputDim != 1024 {
		payload["output_dimension"] = p.outputDim
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://ai.mongodb.com/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed/voyageai: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed/voyageai: request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var errBody struct {
			Detail string `json:"detail"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		if errBody.Detail != "" {
			return nil, fmt.Errorf("embed/voyageai: HTTP %d: %s", resp.StatusCode, errBody.Detail)
		}
		return nil, fmt.Errorf("embed/voyageai: HTTP %d", resp.StatusCode)
	}

	var result struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("embed/voyageai: decode: %w", err)
	}
	if len(result.Data) == 0 || len(result.Data[0].Embedding) == 0 {
		return nil, fmt.Errorf("embed/voyageai: empty embedding in response")
	}
	return result.Data[0].Embedding, nil
}

// ---------------------------------------------------------------------------
// Mock — zero vector for local dev / tests
// ---------------------------------------------------------------------------

type mockProvider struct{ dims int }

func (p *mockProvider) Dims() int { return p.dims }
func (p *mockProvider) Info() string    { return "mock" }

func (p *mockProvider) Embed(_ context.Context, text string) ([]float64, error) {
	// Return a deterministic non-zero unit vector based on string length
	// so different inputs don't collide, useful for smoke tests.
	v := make([]float64, p.dims)
	seed := len(text) + 1
	for i := range v {
		v[i] = math.Sin(float64(i*seed+1)) * 0.1
	}
	// L2 normalize.
	var sumSq float64
	for _, x := range v {
		sumSq += x * x
	}
	if sumSq > 0 {
		scale := 1.0 / math.Sqrt(sumSq)
		for i := range v {
			v[i] *= scale
		}
	}
	return v, nil
}
