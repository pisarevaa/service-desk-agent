package kb

import (
	"context"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

// SearchToolName — имя инструмента поиска по базе знаний.
const SearchToolName = "search_kb"

// SearchInput — аргументы инструмента search_kb.
type SearchInput struct {
	Query string `json:"query" jsonschema_description:"Поисковый запрос своими словами: суть проблемы пользователя, например 'не подключается VPN' или 'сброс пароля'"`
}

// DefaultMinScore — порог релевантности для multilingual-e5-base.
// Подобран на 14 запросах: релевантные фрагменты на первом месте имеют score
// от 0.83, нерелевантные запросы ("рецепт борща") — до 0.79.
// При смене embedding-модели порог нужно подобрать заново.
const DefaultMinScore = 0.80

// SearchToolConfig — параметры поиска для инструмента.
type SearchToolConfig struct {
	TopK int
	// MinScore отсекает слабо связанные фрагменты (score = 1 - косинусное расстояние).
	MinScore float64
}

// NewSearchTool создает инструмент search_kb поверх любого retriever Eino.
func NewSearchTool(r retriever.Retriever, cfg SearchToolConfig) (tool.InvokableTool, error) {
	opts := []retriever.Option{retriever.WithScoreThreshold(cfg.MinScore)}
	if cfg.TopK > 0 {
		opts = append(opts, retriever.WithTopK(cfg.TopK))
	}

	return utils.InferTool(SearchToolName,
		"Ищет ответы в базе знаний ИТ-поддержки: пароли, VPN, почта, принтеры, оборудование, программы, "+
			"доступы, сроки и приоритеты заявок. Вызывай перед ответом на любой вопрос о работе ИТ-сервисов. "+
			"Возвращает фрагменты статей с указанием источника.",
		func(ctx context.Context, in SearchInput) (string, error) {
			query := strings.TrimSpace(in.Query)
			if query == "" {
				return "Пустой запрос: передай суть вопроса в поле query.", nil
			}
			docs, err := r.Retrieve(ctx, query, opts...)
			if err != nil {
				return "", fmt.Errorf("search kb: %w", err)
			}
			if len(docs) == 0 {
				return "В базе знаний ничего не найдено по этому запросу.", nil
			}

			var b strings.Builder
			for i, d := range docs {
				fmt.Fprintf(&b, "[%d] %s", i+1, MetaString(d, MetaTitle))
				if section := MetaString(d, MetaSection); section != "" {
					fmt.Fprintf(&b, " / %s", section)
				}
				fmt.Fprintf(&b, " (источник: %s, релевантность: %.2f)\n%s\n\n",
					MetaString(d, MetaSource), d.Score(), strings.TrimSpace(d.Content))
			}
			return strings.TrimSpace(b.String()), nil
		})
}
