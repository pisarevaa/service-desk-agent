// Команда kb индексирует базу знаний и ищет по ней.
//
//	go run ./cmd/kb index              # загрузить kb/*.md в pgvector
//	go run ./cmd/kb search "не работает VPN"
//	go run ./cmd/kb tool "не работает VPN"   # то же через инструмент search_kb, как его увидит агент
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/components/retriever"

	"service-desk-agent/internal/config"
	"service-desk-agent/internal/db"
	"service-desk-agent/internal/kb"
	"service-desk-agent/internal/llm"
	"service-desk-agent/internal/observability"
)

const usage = `usage:
  kb index [-dir kb]
  kb search [-k 4] [-min 0.8] "запрос"
  kb tool [-k 4] [-min 0.8] "запрос"`

func main() {
	if len(os.Args) < 2 {
		log.Fatal(usage)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		log.Fatal(err)
	}
}

func run(cmd string, args []string) (err error) {
	ctx := context.Background()

	fset := flag.NewFlagSet(cmd, flag.ExitOnError)
	dir := fset.String("dir", "kb", "каталог со статьями (index)")
	topK := fset.Int("k", 4, "сколько фрагментов вернуть (search, tool)")
	minScore := fset.Float64("min", kb.DefaultMinScore, "минимальная релевантность 0..1 (search, tool)")
	if err := fset.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	tracer, err := observability.SetupLangfuse(ctx, cfg.Langfuse)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if shErr := tracer.Shutdown(shutdownCtx); shErr != nil && err == nil {
			err = fmt.Errorf("flush langfuse: %w", shErr)
		}
	}()

	pool, err := db.Open(ctx, cfg.DB.URL)
	if err != nil {
		return err
	}
	defer pool.Close()

	applied, err := db.Migrate(ctx, pool)
	if err != nil {
		return err
	}
	for _, v := range applied {
		log.Printf("migration applied: %s", v)
	}

	emb, err := llm.NewEmbedder(ctx, cfg.Embedding)
	if err != nil {
		return err
	}
	store := kb.NewStore(pool, emb, kb.StoreConfig{
		Model:       cfg.Embedding.Model,
		DocPrefix:   cfg.Embedding.DocPrefix,
		QueryPrefix: cfg.Embedding.QueryPrefix,
	})

	switch cmd {
	case "index":
		return index(ctx, tracer, store, *dir)
	case "search", "tool":
		query := strings.Join(fset.Args(), " ")
		if query == "" {
			return fmt.Errorf("empty query\n%s", usage)
		}
		if cmd == "search" {
			return search(ctx, tracer, store, query, *topK, *minScore)
		}
		return searchTool(ctx, tracer, store, query, *topK, *minScore)
	default:
		return fmt.Errorf("unknown command %q\n%s", cmd, usage)
	}
}

func index(ctx context.Context, tracer *observability.Tracer, store *kb.Store, dir string) (err error) {
	chunks, err := kb.LoadDir(ctx, dir)
	if err != nil {
		return err
	}

	ctx = tracer.StartTrace(ctx, langfuse.WithName("kb-index"), langfuse.WithInput(dir))
	defer func() { tracer.EndTrace(ctx, fmt.Sprintf("chunks=%d err=%v", len(chunks), err)) }()

	start := time.Now()
	ids, err := store.Store(ctx, chunks)
	if err != nil {
		return err
	}
	pruned, err := store.Prune(ctx, ids)
	if err != nil {
		return err
	}
	fmt.Printf("Проиндексировано фрагментов: %d (удалено устаревших: %d) за %s\n",
		len(ids), pruned, time.Since(start).Round(time.Millisecond))
	return nil
}

func search(ctx context.Context, tracer *observability.Tracer, store *kb.Store, query string, topK int, minScore float64) error {
	traceID := observability.NewTraceID()
	ctx = tracer.StartTrace(ctx, langfuse.WithID(traceID), langfuse.WithName("kb-search"), langfuse.WithInput(query))

	docs, err := store.Retrieve(ctx, query, retriever.WithTopK(topK), retriever.WithScoreThreshold(minScore))
	tracer.EndTrace(ctx, fmt.Sprintf("found=%d", len(docs)))
	if err != nil {
		return err
	}

	fmt.Printf("Trace ID: %s\n", traceID)
	for i, d := range docs {
		fmt.Printf("%d. %.3f  %-22s %s / %s\n", i+1, d.Score(), d.ID, kb.MetaString(d, kb.MetaTitle), kb.MetaString(d, kb.MetaSection))
	}
	return nil
}

func searchTool(ctx context.Context, tracer *observability.Tracer, store *kb.Store, query string, topK int, minScore float64) error {
	t, err := kb.NewSearchTool(store, kb.SearchToolConfig{TopK: topK, MinScore: minScore})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(kb.SearchInput{Query: query})
	if err != nil {
		return err
	}
	args := string(raw)

	ctx = tracer.StartTrace(ctx, langfuse.WithName("kb-tool"), langfuse.WithInput(args))
	out, err := t.InvokableRun(ctx, args)
	tracer.EndTrace(ctx, out)
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}
