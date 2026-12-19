package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// Classification — предварительный разбор сообщения пользователя.
type Classification struct {
	Intent    string `json:"intent"`
	Category  string `json:"category"`
	Priority  string `json:"priority"`
	Sentiment string `json:"sentiment"`
	// Error — почему не удалось разобрать ответ модели (тогда поля выше пустые).
	Error string `json:"error,omitempty"`
}

var (
	intents    = []string{"question", "ticket_status", "new_request", "human", "smalltalk", "off_topic"}
	categories = []string{"access", "password", "vpn", "email", "hardware", "software", "printing", "other"}
	priorities = []string{"critical", "high", "medium", "low"}
	sentiments = []string{"positive", "neutral", "negative", "angry"}
)

// classifierHistory — сколько последних реплик видит классификатор.
const classifierHistory = 4

// classifier — граф Eino: модель (узел "classifier") → разбор JSON (узел "parse_classification").
// Узлы с именами видны в Langfuse как отдельные наблюдения.
type classifier struct {
	run compose.Runnable[[]*schema.Message, Classification]
}

func newClassifier(ctx context.Context, cm model.BaseChatModel) (*classifier, error) {
	r, err := compose.NewChain[[]*schema.Message, Classification]().
		AppendChatModel(cm, compose.WithNodeName("classifier")).
		AppendLambda(compose.InvokableLambda(func(_ context.Context, msg *schema.Message) (Classification, error) {
			return parseClassification(msg.Content), nil
		}), compose.WithNodeName("parse_classification")).
		Compile(ctx, compose.WithGraphName("classify"))
	if err != nil {
		return nil, fmt.Errorf("compile classifier: %w", err)
	}
	return &classifier{run: r}, nil
}

func (c *classifier) classify(ctx context.Context, instruction string, history []*schema.Message, text string) (Classification, error) {
	var b strings.Builder
	if len(history) > 0 {
		b.WriteString("Предыдущие реплики:\n")
		for _, m := range history[max(0, len(history)-classifierHistory):] {
			who := "Пользователь"
			if m.Role == schema.Assistant {
				who = "Ассистент"
			}
			fmt.Fprintf(&b, "%s: %s\n", who, truncateRunes(m.Content, 400))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Последнее сообщение пользователя:\n%s", text)

	return c.run.Invoke(ctx, []*schema.Message{
		schema.SystemMessage(instruction),
		schema.UserMessage(b.String()),
	})
}

// parseClassification достает JSON из ответа модели (он может быть в ```json или с текстом вокруг)
// и приводит значения к допустимым. Неизвестные значения становятся пустыми.
func parseClassification(content string) Classification {
	start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return Classification{Error: "no JSON in classifier output"}
	}
	var c Classification
	if err := json.Unmarshal([]byte(content[start:end+1]), &c); err != nil {
		return Classification{Error: "invalid JSON: " + err.Error()}
	}
	c.Error = ""
	c.Intent = oneOf(c.Intent, intents)
	c.Category = oneOf(c.Category, categories)
	c.Priority = oneOf(c.Priority, priorities)
	c.Sentiment = oneOf(c.Sentiment, sentiments)
	return c
}

func oneOf(v string, allowed []string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if slices.Contains(allowed, v) {
		return v
	}
	return ""
}

// describe — текст для системного промпта агента.
func (c Classification) describe() string {
	if c.Error != "" || c.Intent == "" {
		return "нет данных"
	}
	lines := []string{
		"намерение: " + c.Intent,
		"категория: " + orDash(c.Category),
		"приоритет: " + orDash(c.Priority),
		"тон: " + orDash(c.Sentiment),
	}
	switch {
	case c.Intent == "human":
		lines = append(lines, "Пользователь просит специалиста — передай обращение через escalate_to_human.")
	case c.Sentiment == "angry":
		lines = append(lines, "Пользователь раздражен — извинись и предложи передать обращение специалисту.")
	case c.Priority == "critical":
		lines = append(lines, "Возможен критический инцидент: если это инцидент безопасности, утечка, потеря "+
			"устройства или массовый сбой — обязательно вызови escalate_to_human в этом же ответе.")
	}
	return strings.Join(lines, "\n")
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
