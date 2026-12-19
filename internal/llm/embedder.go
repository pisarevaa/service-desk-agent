package llm

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino-ext/components/embedding/openai"
	"github.com/cloudwego/eino/components/embedding"

	"service-desk-agent/internal/config"
)

// NewEmbedder создает embedding-модель с OpenAI-совместимым API
// (LM Studio, OpenAI, OpenCode Go и другие).
func NewEmbedder(ctx context.Context, cfg config.EmbeddingConfig) (embedding.Embedder, error) {
	apiKey := cfg.APIKey
	if apiKey == "" {
		apiKey = "not-needed" // компонент требует непустой ключ, локальному серверу он не нужен
	}
	emb, err := openai.NewEmbedder(ctx, &openai.EmbeddingConfig{
		BaseURL: cfg.BaseURL,
		APIKey:  apiKey,
		Model:   cfg.Model,
	})
	if err != nil {
		return nil, fmt.Errorf("create embedder: %w", err)
	}
	return emb, nil
}
