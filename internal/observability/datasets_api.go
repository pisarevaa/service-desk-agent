package observability

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// Dataset — датасет в Langfuse.
type Dataset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// DatasetItem — элемент датасета. Langfuse обновляет элемент с тем же ID (ID уникален в проекте).
type DatasetItem struct {
	ID             string         `json:"id"`
	DatasetName    string         `json:"datasetName"`
	Input          any            `json:"input,omitempty"`
	ExpectedOutput any            `json:"expectedOutput,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

// EnsureDataset возвращает датасет по имени и создает его, если его нет.
func (c *LangfuseAPI) EnsureDataset(ctx context.Context, name, description string) (Dataset, error) {
	var ds Dataset
	err := c.do(ctx, http.MethodGet, "/api/public/v2/datasets/"+url.PathEscape(name), nil, &ds)
	if err == nil || !IsNotFound(err) {
		return ds, err
	}
	body, err := json.Marshal(map[string]string{"name": name, "description": description})
	if err != nil {
		return Dataset{}, err
	}
	err = c.do(ctx, http.MethodPost, "/api/public/v2/datasets", body, &ds)
	return ds, err
}

// UpsertDatasetItem создает или обновляет элемент датасета.
func (c *LangfuseAPI) UpsertDatasetItem(ctx context.Context, item DatasetItem) error {
	body, err := json.Marshal(item)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/api/public/dataset-items", body, nil)
}
