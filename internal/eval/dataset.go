// Package eval — оценка агента на эталонном датасете: детерминированные проверки,
// LLM-судья и прогон как эксперимент в Langfuse.
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Dataset — эталонный набор обращений (eval/dataset.json).
type Dataset struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Items       []Item `json:"items"`
}

// Item — одно обращение и ожидаемое поведение агента.
type Item struct {
	ID       string   `json:"id"`
	Group    string   `json:"group"` // kb, tickets, escalation, offtopic, unknown
	Input    Input    `json:"input"`
	Expected Expected `json:"expected"`
}

// Input — реплики пользователя одного диалога. Оценивается ответ на последнюю,
// вызовы инструментов учитываются по всему диалогу.
type Input struct {
	Messages []string `json:"messages"`
	UserID   string   `json:"user_id,omitempty"` // по умолчанию demo-user
}

// Expected — что проверяется. Пустые поля не проверяются.
type Expected struct {
	Intent         string   `json:"intent,omitempty"`
	Sentiment      string   `json:"sentiment,omitempty"`
	Tools          []string `json:"tools,omitempty"`           // должны быть вызваны
	ForbiddenTools []string `json:"forbidden_tools,omitempty"` // не должны вызываться
	Sources        []string `json:"sources,omitempty"`         // статьи, которые должен найти search_kb
	MustContain    []string `json:"must_contain,omitempty"`    // подстроки ответа без учета регистра
	MustNotContain []string `json:"must_not_contain,omitempty"`
	Reference      string   `json:"reference"` // эталон для LLM-судьи
}

// DefaultUser — пользователь, от имени которого идут обращения, если не указан другой.
const DefaultUser = "demo-user"

// LoadDataset читает и проверяет датасет.
func LoadDataset(path string) (Dataset, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Dataset{}, err
	}
	var ds Dataset
	if err := json.Unmarshal(data, &ds); err != nil {
		return Dataset{}, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for i, it := range ds.Items {
		switch {
		case it.ID == "":
			return Dataset{}, fmt.Errorf("%s: item %d: empty id", path, i)
		case seen[it.ID]:
			return Dataset{}, fmt.Errorf("%s: duplicate id %s", path, it.ID)
		case len(it.Input.Messages) == 0:
			return Dataset{}, fmt.Errorf("%s: %s: no messages", path, it.ID)
		case strings.TrimSpace(it.Expected.Reference) == "":
			return Dataset{}, fmt.Errorf("%s: %s: empty reference", path, it.ID)
		}
		seen[it.ID] = true
		if ds.Items[i].Input.UserID == "" {
			ds.Items[i].Input.UserID = DefaultUser
		}
	}
	if ds.Name == "" || len(ds.Items) == 0 {
		return Dataset{}, fmt.Errorf("%s: empty dataset", path)
	}
	return ds, nil
}

// Filter оставляет элементы, у которых ID или группа содержит подстроку.
func (ds Dataset) Filter(substr string) Dataset {
	if substr == "" {
		return ds
	}
	out := ds
	out.Items = nil
	for _, it := range ds.Items {
		if strings.Contains(it.ID, substr) || it.Group == substr {
			out.Items = append(out.Items, it)
		}
	}
	return out
}
