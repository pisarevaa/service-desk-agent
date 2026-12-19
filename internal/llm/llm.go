// Package llm создает chat-модель для агента.
package llm

import (
	"context"
	"fmt"

	"github.com/cloudwego/eino-ext/components/model/deepseek"
	"github.com/cloudwego/eino/components/model"

	"service-desk-agent/internal/config"
)

// NewChatModel создает DeepSeek-модель. Компонент deepseek из eino-ext
// работает с любым OpenAI-совместимым endpoint: с локальным LM Studio,
// с DeepSeek API и с другими провайдерами.
func NewChatModel(ctx context.Context, cfg config.LLMConfig) (model.ToolCallingChatModel, error) {
	apiKey := cfg.APIKey
	if apiKey == "" {
		// Компонент требует непустой ключ, а локальному серверу он не нужен.
		apiKey = "not-needed"
	}
	cm, err := deepseek.NewChatModel(ctx, &deepseek.ChatModelConfig{
		BaseURL:     cfg.BaseURL,
		APIKey:      apiKey,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
	})
	if err != nil {
		return nil, fmt.Errorf("create deepseek chat model: %w", err)
	}
	return withThinkStripper(cm), nil
}
