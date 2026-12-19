// Команда eval — оценка агента на эталонном датасете как эксперимент Langfuse.
//
//	go run ./cmd/eval push                              # загрузить eval/dataset.json в Langfuse
//	go run ./cmd/eval run                               # прогон на промптах production
//	go run ./cmd/eval run -label staging -name "v2"     # прогон на версии с меткой staging
//	go run ./cmd/eval run -only escalation              # только группа или ID, содержащий подстроку
//	go run ./cmd/eval compare eval/results/a.json eval/results/b.json
//
// Прогон работает на временной копии базы: миграции и демо-заявки свежие, база знаний
// копируется из рабочей базы (нужен make kb-index). Заявки, созданные агентом, исчезают вместе с ней.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"service-desk-agent/internal/app"
	"service-desk-agent/internal/config"
	"service-desk-agent/internal/db"
	"service-desk-agent/internal/eval"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "push":
		err = push(ctx, os.Args[2:])
	case "run":
		err = run(ctx, os.Args[2:])
	case "compare":
		err = compare(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: eval push | run [-label l] [-name n] [-only s] [-no-judge] | compare a.json b.json")
	os.Exit(2)
}

func push(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	file := fs.String("dataset", "eval/dataset.json", "файл датасета")
	fs.Parse(args)
	ds, err := eval.LoadDataset(*file)
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	info, err := eval.PushDataset(ctx, observability.NewLangfuseAPI(cfg.Langfuse), ds)
	if err != nil {
		return err
	}
	fmt.Printf("Датасет %s (id %s): загружено %d элементов\n", ds.Name, info.ID, len(ds.Items))
	return nil
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	file := fs.String("dataset", "eval/dataset.json", "файл датасета")
	label := fs.String("label", "", "метка промптов агента (по умолчанию LANGFUSE_PROMPT_LABEL или production)")
	name := fs.String("name", "", "имя эксперимента (по умолчанию <метка> <время>)")
	desc := fs.String("desc", "", "описание эксперимента")
	only := fs.String("only", "", "только элементы, чей ID содержит подстроку, или группа")
	noJudge := fs.Bool("no-judge", false, "без LLM-судьи")
	out := fs.String("out", "eval/results", "куда сохранить отчет")
	fs.Parse(args)

	ds, err := eval.LoadDataset(*file)
	if err != nil {
		return err
	}
	ds = ds.Filter(*only)
	if len(ds.Items) == 0 {
		return fmt.Errorf("нет элементов для -only %q", *only)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if *label != "" {
		cfg.Langfuse.PromptLabel = *label
	}
	if *name == "" {
		*name = fmt.Sprintf("%s %s", cfg.Langfuse.PromptLabel, time.Now().Format("2006-01-02 15:04"))
	}

	tempURL, drop, err := evalDatabase(ctx, cfg.DB.URL)
	if err != nil {
		return err
	}
	defer func() {
		if err := drop(context.WithoutCancel(ctx)); err != nil {
			log.Print(err)
		}
	}()
	cfg.DB.URL = tempURL

	a, err := app.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := a.Close(); err != nil {
			log.Print(err)
		}
	}()

	r := &eval.Runner{Agent: a.Agent, Langfuse: a.Langfuse, Prompts: a.Prompts, Log: os.Stdout}
	if !*noJudge {
		r.Judge = &eval.Judge{
			Model: a.ChatModel,
			// Судья всегда на production: сравниваемые прогоны должен оценивать один и тот же судья.
			Prompts: prompts.NewStore(a.Langfuse, prompts.ProductionLabel, time.Hour, eval.DefaultPrompts()),
			Tracer:  a.Tracer,
		}
	}
	rep, err := r.Run(ctx, ds, eval.RunConfig{
		Name: *name, Description: *desc, PromptLabel: cfg.Langfuse.PromptLabel, Model: cfg.LLM.Model,
	})
	if rep != nil && len(rep.Items) > 0 {
		eval.PrintSummary(os.Stdout, rep)
		path, saveErr := eval.Save(*out, rep)
		if saveErr != nil {
			return errors.Join(err, saveErr)
		}
		fmt.Printf("\nОтчет: %s\nВ Langfuse: Datasets → %s → Experiments (трейсы в environment %q)\n",
			path, ds.Name, observability.ExperimentEnvironment)
	}
	return err
}

// evalDatabase создает временную базу с миграциями и копией базы знаний из рабочей.
func evalDatabase(ctx context.Context, url string) (string, func(context.Context) error, error) {
	src, err := db.Open(ctx, url)
	if err != nil {
		return "", nil, err
	}
	defer src.Close()

	tempURL, drop, err := db.CreateTemp(ctx, url, "eval")
	if err != nil {
		return "", nil, err
	}
	dst, err := db.Open(ctx, tempURL)
	if err == nil {
		defer dst.Close()
		var n int64
		n, err = copyKB(ctx, src, dst)
		if err == nil && n == 0 {
			err = errors.New("база знаний пуста: сначала make kb-index")
		}
	}
	if err != nil {
		_ = drop(context.WithoutCancel(ctx))
		return "", nil, err
	}
	return tempURL, drop, nil
}

// copyKB копирует фрагменты базы знаний с эмбеддингами: без повторных вызовов embedding-модели.
func copyKB(ctx context.Context, src, dst *pgxpool.Pool) (int64, error) {
	cols := []string{"id", "source", "title", "section", "content", "content_hash", "embedding", "updated_at"}
	rows, err := src.Query(ctx, "SELECT id, source, title, section, content, content_hash, embedding, updated_at FROM kb_chunks")
	if err != nil {
		return 0, fmt.Errorf("read kb_chunks: %w", err)
	}
	var data [][]any
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			rows.Close()
			return 0, err
		}
		data = append(data, vals)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n, err := dst.CopyFrom(ctx, pgx.Identifier{"kb_chunks"}, cols, pgx.CopyFromRows(data))
	if err != nil {
		return 0, fmt.Errorf("copy kb_chunks: %w", err)
	}
	return n, nil
}

func compare(args []string) error {
	if len(args) != 2 {
		usage()
	}
	a, err := eval.LoadReport(args[0])
	if err != nil {
		return err
	}
	b, err := eval.LoadReport(args[1])
	if err != nil {
		return err
	}
	eval.PrintComparison(os.Stdout, a, b)
	return nil
}
