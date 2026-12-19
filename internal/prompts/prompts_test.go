package prompts

import (
	"context"
	"errors"
	"testing"
	"time"

	"service-desk-agent/internal/observability"
)

type fakeFetcher struct {
	calls   int
	version int
	err     error
}

func (f *fakeFetcher) GetPrompt(_ context.Context, name, label string) (observability.PromptVersion, error) {
	f.calls++
	if f.err != nil {
		return observability.PromptVersion{}, f.err
	}
	return observability.PromptVersion{Name: name, Version: f.version, Type: "text", Prompt: "v" + string(rune('0'+f.version)) + " " + label}, nil
}

func TestStore(t *testing.T) {
	f := &fakeFetcher{version: 1}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	s := NewStore(f, "production", 30*time.Second, map[string]string{"sys": "из кода"})
	s.now = func() time.Time { return now }
	ctx := context.Background()

	if p := s.Get(ctx, "sys"); p.Version != 1 || p.Text != "v1 production" || p.Label != "production" {
		t.Fatalf("first get: %+v", p)
	}
	s.Get(ctx, "sys")
	if f.calls != 1 {
		t.Errorf("cache within TTL: %d fetches", f.calls)
	}

	// Новая версия в Langfuse подхватывается после TTL.
	f.version = 2
	now = now.Add(31 * time.Second)
	if p := s.Get(ctx, "sys"); p.Version != 2 {
		t.Errorf("after TTL: %+v", p)
	}

	// Langfuse недоступен — остается последняя версия, повторная попытка только после TTL.
	f.err = errors.New("connection refused")
	now = now.Add(31 * time.Second)
	if p := s.Get(ctx, "sys"); p.Version != 2 {
		t.Errorf("stale on error: %+v", p)
	}
	calls := f.calls
	s.Get(ctx, "sys")
	if f.calls != calls {
		t.Error("failed fetch must be cached for TTL too")
	}

	// Промпта нет и раньше не было — текст из кода с версией 0.
	if p := s.Get(ctx, "other"); p.Version != 0 || p.Name != "other" || p.Text != "" {
		t.Errorf("unknown prompt: %+v", p)
	}
	if p := s.Get(ctx, "sys"); p.Ref() != (observability.PromptRef{Name: "sys", Version: 2}) {
		t.Errorf("ref: %+v", p.Ref())
	}
}

func TestStaticAndCompile(t *testing.T) {
	s := Static(map[string]string{"sys": "Сейчас {{now}}. {{classification}} {{unknown}}"})
	p := s.Get(context.Background(), "sys")
	if p.Version != 0 {
		t.Errorf("static version: %d", p.Version)
	}
	got := p.Compile(map[string]string{"now": "пятница", "classification": "вопрос"})
	if got != "Сейчас пятница. вопрос {{unknown}}" {
		t.Errorf("compile: %q", got)
	}
}

// labelFetcher отдает версии только по известным меткам, иначе 404 как Langfuse.
type labelFetcher map[string]int

func (f labelFetcher) GetPrompt(_ context.Context, name, label string) (observability.PromptVersion, error) {
	v, ok := f[name+"@"+label]
	if !ok {
		return observability.PromptVersion{}, &observability.APIError{Status: 404}
	}
	return observability.PromptVersion{Name: name, Version: v, Type: "text", Prompt: label}, nil
}

func TestStoreFallsBackToProduction(t *testing.T) {
	s := NewStore(labelFetcher{"sys@staging": 2, "sys@production": 1, "cls@production": 1},
		"staging", time.Minute, nil)
	if p := s.Get(context.Background(), "sys"); p.Version != 2 || p.Label != "staging" {
		t.Errorf("sys: %+v", p)
	}
	if p := s.Get(context.Background(), "cls"); p.Version != 1 || p.Label != "production" {
		t.Errorf("cls without staging must use production: %+v", p)
	}
}
