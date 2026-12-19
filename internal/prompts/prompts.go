// Package prompts берет промпты из Langfuse Prompt Management с кэшем и запасным вариантом.
//
// Агент не должен ломаться, если Langfuse недоступен или промпт еще не создан:
// тогда используется последняя полученная версия, а если ее нет — текст из кода (версия 0).
package prompts

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"service-desk-agent/internal/observability"
)

// ProductionLabel — метка рабочих версий промптов.
const ProductionLabel = "production"

// Prompt — текст промпта и его происхождение.
type Prompt struct {
	Name    string
	Version int // 0 — локальный текст из кода
	Label   string
	Text    string
}

// Ref — ссылка на версию для связи генерации с промптом в Langfuse.
func (p Prompt) Ref() observability.PromptRef {
	return observability.PromptRef{Name: p.Name, Version: p.Version}
}

// Compile подставляет переменные в синтаксисе Langfuse: {{name}}.
func (p Prompt) Compile(vars map[string]string) string {
	pairs := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	return strings.NewReplacer(pairs...).Replace(p.Text)
}

// Fetcher читает версию промпта по метке (реализует observability.LangfuseAPI).
type Fetcher interface {
	GetPrompt(ctx context.Context, name, label string) (observability.PromptVersion, error)
}

// Store отдает промпты из Langfuse и кэширует их на TTL.
type Store struct {
	fetcher   Fetcher // nil — только локальные тексты
	label     string
	ttl       time.Duration
	timeout   time.Duration
	fallbacks map[string]string

	mu    sync.Mutex
	cache map[string]entry
	now   func() time.Time
}

type entry struct {
	prompt  Prompt
	checked time.Time
}

// NewStore создает хранилище. fallbacks — тексты из кода по имени промпта.
func NewStore(f Fetcher, label string, ttl time.Duration, fallbacks map[string]string) *Store {
	return &Store{
		fetcher:   f,
		label:     label,
		ttl:       ttl,
		timeout:   3 * time.Second,
		fallbacks: fallbacks,
		cache:     map[string]entry{},
		now:       time.Now,
	}
}

// Static — хранилище только с локальными текстами (для тестов и работы без Langfuse).
func Static(texts map[string]string) *Store { return NewStore(nil, "", 0, texts) }

// Get возвращает промпт и никогда не падает: свежий кэш → Langfuse (метка store, при ее отсутствии
// у промпта — production) → устаревший кэш → текст из кода.
// Неудачная попытка тоже запоминается на TTL, чтобы недоступный Langfuse не тормозил каждый ответ.
func (s *Store) Get(ctx context.Context, name string) Prompt {
	if s.fetcher == nil {
		return Prompt{Name: name, Text: s.fallbacks[name]}
	}
	s.mu.Lock()
	cached, ok := s.cache[name]
	s.mu.Unlock()
	if ok && s.now().Sub(cached.checked) < s.ttl {
		return cached.prompt
	}

	p, err := s.fetch(ctx, name)
	if err != nil {
		switch {
		case ok:
			p = cached.prompt
			log.Printf("prompts: %s: %v; оставляю версию %d", name, err, p.Version)
		default:
			p = Prompt{Name: name, Text: s.fallbacks[name]}
			log.Printf("prompts: %s: %v; использую текст из кода (создать в Langfuse: make prompts)", name, err)
		}
	} else if ok && cached.prompt.Version != p.Version {
		log.Printf("prompts: %s: версия %d → %d (метка %s)", name, cached.prompt.Version, p.Version, p.Label)
	}

	s.mu.Lock()
	s.cache[name] = entry{prompt: p, checked: s.now()}
	s.mu.Unlock()
	return p
}

func (s *Store) fetch(ctx context.Context, name string) (Prompt, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	label := s.label
	v, err := s.fetcher.GetPrompt(ctx, name, label)
	// Экспериментальная метка (например staging) может быть только у части промптов:
	// для остальных берем production, а не текст из кода.
	if err != nil && observability.IsNotFound(err) && label != "" && label != ProductionLabel {
		label = ProductionLabel
		v, err = s.fetcher.GetPrompt(ctx, name, label)
	}
	if err != nil {
		return Prompt{}, err
	}
	return Prompt{Name: v.Name, Version: v.Version, Label: label, Text: v.Prompt}, nil
}
