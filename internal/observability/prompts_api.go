package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// PromptVersion — версия текстового промпта в Langfuse Prompt Management.
type PromptVersion struct {
	Name          string   `json:"name"`
	Version       int      `json:"version"`
	Type          string   `json:"type"`
	Prompt        string   `json:"-"`
	Labels        []string `json:"labels"`
	CommitMessage string   `json:"commitMessage"`
}

// PromptSummary — промпт в списке: все версии и метки.
type PromptSummary struct {
	Name     string   `json:"name"`
	Versions []int    `json:"versions"`
	Labels   []string `json:"labels"`
}

// NewPrompt — новая версия текстового промпта.
type NewPrompt struct {
	Name          string
	Prompt        string
	Labels        []string // например production; метку latest Langfuse ставит сам
	CommitMessage string
}

// GetPrompt возвращает версию промпта с меткой label (пустая — production).
// Если такой метки нет, Langfuse отвечает 404 (см. IsNotFound) и не подставляет другую версию.
func (c *LangfuseAPI) GetPrompt(ctx context.Context, name, label string) (PromptVersion, error) {
	path := "/api/public/v2/prompts/" + url.PathEscape(name)
	if label != "" {
		path += "?label=" + url.QueryEscape(label)
	}
	var raw rawPrompt
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return PromptVersion{}, err
	}
	return raw.decode()
}

// CreatePrompt создает новую версию текстового промпта (или сам промпт, если его еще нет).
func (c *LangfuseAPI) CreatePrompt(ctx context.Context, p NewPrompt) (PromptVersion, error) {
	labels := p.Labels
	if labels == nil {
		labels = []string{}
	}
	body, err := json.Marshal(map[string]any{
		"type":          "text",
		"name":          p.Name,
		"prompt":        p.Prompt,
		"labels":        labels,
		"commitMessage": p.CommitMessage,
	})
	if err != nil {
		return PromptVersion{}, err
	}
	var raw rawPrompt
	if err := c.do(ctx, http.MethodPost, "/api/public/v2/prompts", body, &raw); err != nil {
		return PromptVersion{}, err
	}
	return raw.decode()
}

// AddPromptLabels ставит метки на версию промпта. Метки уникальны в пределах промпта: Langfuse снимает их
// с других версий, а прежние метки этой версии оставляет. Так делается выпуск и откат версии.
func (c *LangfuseAPI) AddPromptLabels(ctx context.Context, name string, version int, labels []string) (PromptVersion, error) {
	body, err := json.Marshal(map[string]any{"newLabels": labels})
	if err != nil {
		return PromptVersion{}, err
	}
	path := fmt.Sprintf("/api/public/v2/prompts/%s/versions/%d", url.PathEscape(name), version)
	var raw rawPrompt
	if err := c.do(ctx, http.MethodPatch, path, body, &raw); err != nil {
		return PromptVersion{}, err
	}
	return raw.decode()
}

// ListPrompts возвращает промпты проекта (до 100).
func (c *LangfuseAPI) ListPrompts(ctx context.Context) ([]PromptSummary, error) {
	var resp struct {
		Data []PromptSummary `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/public/v2/prompts?limit=100", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// rawPrompt — ответ Langfuse: у text-промпта поле prompt — строка, у chat — массив сообщений.
type rawPrompt struct {
	PromptVersion
	Prompt json.RawMessage `json:"prompt"`
}

func (r rawPrompt) decode() (PromptVersion, error) {
	p := r.PromptVersion
	if p.Type != "text" {
		return PromptVersion{}, fmt.Errorf("langfuse prompt %q v%d: type %q, supported only text", p.Name, p.Version, p.Type)
	}
	if err := json.Unmarshal(r.Prompt, &p.Prompt); err != nil {
		return PromptVersion{}, fmt.Errorf("langfuse prompt %q: decode text: %w", p.Name, err)
	}
	return p, nil
}
