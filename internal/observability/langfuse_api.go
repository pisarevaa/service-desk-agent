package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"service-desk-agent/internal/config"
)

// Типы значений score в Langfuse.
const (
	ScoreBoolean     = "BOOLEAN"
	ScoreCategorical = "CATEGORICAL"
	ScoreNumeric     = "NUMERIC"
)

// Score — оценка трейса. Langfuse перезаписывает score, только если совпадают
// ID, Name и дата Timestamp; иначе появляется второй. Поэтому для оценок, которые
// пользователь может поменять, ID и Timestamp должны быть стабильными.
type Score struct {
	ID      string `json:"id,omitempty"`
	TraceID string `json:"traceId"`
	// ObservationID — наблюдение внутри трейса; для элемента эксперимента — корневое.
	ObservationID string    `json:"observationId,omitempty"`
	Name          string    `json:"name"`
	Value         any       `json:"value"`
	DataType      string    `json:"dataType,omitempty"`
	Comment       string    `json:"comment,omitempty"`
	Timestamp     time.Time `json:"timestamp,omitzero"`
}

// ScoreID — стабильный ID score для пары трейс + имя оценки.
func ScoreID(traceID, name string) string { return traceID + "-" + name }

// LangfuseAPI — клиент публичного REST API Langfuse для того, чего нет в callback-обработчике:
// scores и ID проекта для ссылок на трейсы. В Langfuse v4 (режим events_only)
// чтение трейсов и scores через этот API отключено, запись scores работает.
type LangfuseAPI struct {
	host       string
	publicKey  string
	secretKey  string
	httpClient *http.Client
}

func NewLangfuseAPI(cfg config.LangfuseConfig) *LangfuseAPI {
	return &LangfuseAPI{
		host:       strings.TrimRight(cfg.Host, "/"),
		publicKey:  cfg.PublicKey,
		secretKey:  cfg.SecretKey,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// CreateScore отправляет score.
func (c *LangfuseAPI) CreateScore(ctx context.Context, s Score) error {
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/api/public/scores", body, nil)
}

// ProjectID возвращает ID проекта, к которому относятся ключи.
func (c *LangfuseAPI) ProjectID(ctx context.Context) (string, error) {
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/public/projects", nil, &resp); err != nil {
		return "", err
	}
	if len(resp.Data) == 0 {
		return "", fmt.Errorf("langfuse: no project for these keys")
	}
	return resp.Data[0].ID, nil
}

// TraceURL — ссылка на трейс в интерфейсе Langfuse.
func (c *LangfuseAPI) TraceURL(projectID, traceID string) string {
	return c.host + "/project/" + url.PathEscape(projectID) + "/traces/" + url.PathEscape(traceID)
}

// SessionURL — ссылка на сессию (все трейсы диалога) в интерфейсе Langfuse.
func (c *LangfuseAPI) SessionURL(projectID, sessionID string) string {
	return c.host + "/project/" + url.PathEscape(projectID) + "/sessions/" + url.PathEscape(sessionID)
}

// APIError — ответ Langfuse с кодом не 2xx.
type APIError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("langfuse %s %s: %d %s: %s", e.Method, e.Path, e.Status, http.StatusText(e.Status), e.Body)
}

// IsNotFound — Langfuse ответил 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

func (c *LangfuseAPI) do(ctx context.Context, method, path string, body []byte, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.host+path, reader)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.publicKey, c.secretKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("langfuse %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("langfuse %s %s: read body: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: string(bytes.TrimSpace(data))}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("langfuse %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}
