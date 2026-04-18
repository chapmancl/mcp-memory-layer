//go:build bedrock

package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
)

type bedrockProvider struct {
	client  *bedrockruntime.Client
	modelID string
	dims    int
}

func newBedrockProvider() (Provider, error) {
	cfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		return nil, fmt.Errorf("embed/bedrock: load AWS config: %w", err)
	}

	modelID := os.Getenv("BEDROCK_EMBED_MODEL")
	if modelID == "" {
		modelID = "amazon.titan-embed-text-v2:0"
	}

	return &bedrockProvider{
		client:  bedrockruntime.NewFromConfig(cfg),
		modelID: modelID,
		dims:    1024,
	}, nil
}

func (p *bedrockProvider) Dims() int  { return p.dims }
func (p *bedrockProvider) Info() string { return "bedrock model=" + p.modelID }

func (p *bedrockProvider) Embed(ctx context.Context, text string) ([]float64, error) {
	body, err := json.Marshal(map[string]any{
		"inputText":  text,
		"dimensions": p.dims,
		"normalize":  true,
	})
	if err != nil {
		return nil, fmt.Errorf("embed/bedrock: marshal request: %w", err)
	}

	out, err := p.client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
		ModelId:     aws.String(p.modelID),
		ContentType: aws.String("application/json"),
		Accept:      aws.String("application/json"),
		Body:        body,
	})
	if err != nil {
		return nil, fmt.Errorf("embed/bedrock: InvokeModel: %w", err)
	}

	var resp struct {
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(out.Body, &resp); err != nil {
		return nil, fmt.Errorf("embed/bedrock: decode response: %w", err)
	}
	if len(resp.Embedding) == 0 {
		return nil, fmt.Errorf("embed/bedrock: empty embedding in response")
	}
	return resp.Embedding, nil
}
