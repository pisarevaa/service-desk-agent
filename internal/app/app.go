// Package app собирает зависимости приложения: Langfuse, база, модели, инструменты, агент.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/jackc/pgx/v5/pgxpool"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/config"
	"service-desk-agent/internal/db"
	"service-desk-agent/internal/kb"
	"service-desk-agent/internal/llm"
	"service-desk-agent/internal/memory"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
	"service-desk-agent/internal/tickets"
)

// App — собранное приложение.
type App struct {
	Config  config.Config
	Agent   *agent.Agent
	Tickets *tickets.Repo
	Tracer  *observability.Tracer
	Pool    *pgxpool.Pool
	// Langfuse — REST API Langfuse: scores, промпты, датасеты, ссылки на трейсы.
	Langfuse *observability.LangfuseAPI
	// ChatModel — модель агента (нужна, например, LLM-судье при оценке).
	ChatModel model.ToolCallingChatModel
	// Prompts — промпты агента из Langfuse.
	Prompts *prompts.Store
}

// New загружает настройки, подключается ко всем сервисам и применяет миграции.
func New(ctx context.Context) (*App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	return NewWithConfig(ctx, cfg)
}

// NewWithConfig собирает приложение с готовыми настройками
// (прогон оценки подменяет базу и метку промптов).
func NewWithConfig(ctx context.Context, cfg config.Config) (_ *App, err error) {
	a := &App{Config: cfg}
	ok := false
	defer func() {
		if !ok {
			a.Close()
		}
	}()

	if a.Tracer, err = observability.SetupLangfuse(ctx, cfg.Langfuse); err != nil {
		return nil, err
	}
	a.Langfuse = observability.NewLangfuseAPI(cfg.Langfuse)
	if a.Pool, err = db.Open(ctx, cfg.DB.URL); err != nil {
		return nil, err
	}
	applied, err := db.Migrate(ctx, a.Pool)
	if err != nil {
		return nil, err
	}
	for _, v := range applied {
		log.Printf("migration applied: %s", v)
	}

	if a.ChatModel, err = llm.NewChatModel(ctx, cfg.LLM); err != nil {
		return nil, err
	}
	emb, err := llm.NewEmbedder(ctx, cfg.Embedding)
	if err != nil {
		return nil, err
	}

	store := kb.NewStore(a.Pool, emb, kb.StoreConfig{
		Model:       cfg.Embedding.Model,
		DocPrefix:   cfg.Embedding.DocPrefix,
		QueryPrefix: cfg.Embedding.QueryPrefix,
	})
	searchTool, err := kb.NewSearchTool(store, kb.SearchToolConfig{TopK: 4, MinScore: kb.DefaultMinScore})
	if err != nil {
		return nil, err
	}
	a.Tickets = tickets.NewRepo(a.Pool)
	ticketTools, err := tickets.NewTools(a.Tickets)
	if err != nil {
		return nil, err
	}

	a.Prompts = prompts.NewStore(a.Langfuse, cfg.Langfuse.PromptLabel, cfg.Langfuse.PromptCacheTTL, agent.DefaultPrompts())
	a.Agent, err = agent.New(ctx, agent.Config{
		Model:   a.ChatModel,
		Tools:   append([]tool.BaseTool{searchTool}, ticketTools...),
		Memory:  memory.NewInMemory(20, 2*time.Hour),
		Prompts: a.Prompts,
		Tracer:  a.Tracer,
		Release: cfg.Langfuse.Release,
	})
	if err != nil {
		return nil, err
	}

	ok = true
	return a, nil
}

// Close отправляет оставшиеся трейсы и закрывает соединения.
func (a *App) Close() error {
	var errs []error
	if a.Tracer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := a.Tracer.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("flush langfuse: %w", err))
		}
	}
	if a.Pool != nil {
		a.Pool.Close()
	}
	return errors.Join(errs...)
}
