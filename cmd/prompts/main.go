// Команда prompts управляет промптами агента в Langfuse Prompt Management.
//
//	go run ./cmd/prompts list                          # промпты, версии и метки
//	go run ./cmd/prompts seed                          # создать недостающие промпты из кода с меткой production
//	go run ./cmd/prompts show support-agent-system     # текст версии с меткой (-label, по умолчанию production)
//	go run ./cmd/prompts push support-agent-system -file v2.txt -label staging -m "Короче ответы"
//	go run ./cmd/prompts label support-agent-system 1 production   # выпуск или откат: метка переезжает на версию 1
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/config"
	"service-desk-agent/internal/eval"
	"service-desk-agent/internal/observability"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	api := observability.NewLangfuseAPI(cfg.Langfuse)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "list":
		err = list(ctx, api)
	case "seed":
		err = seed(ctx, api)
	case "show":
		err = show(ctx, api, args)
	case "push":
		err = push(ctx, api, args)
	case "label":
		err = label(ctx, api, args)
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: prompts list | seed | show <name> [-label l] | push <name> -file f [-label l] [-m msg] | label <name> <version> <label>...")
	os.Exit(2)
}

func list(ctx context.Context, api *observability.LangfuseAPI) error {
	items, err := api.ListPrompts(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		fmt.Println("Промптов нет. Создать из кода: go run ./cmd/prompts seed")
	}
	for _, p := range items {
		fmt.Printf("%-28s версии %v, метки %v\n", p.Name, p.Versions, p.Labels)
	}
	return nil
}

// seed создает промпты, которых еще нет в Langfuse. Существующие не трогает:
// их могли поменять в интерфейсе Langfuse.
func seed(ctx context.Context, api *observability.LangfuseAPI) error {
	defaults := agent.DefaultPrompts()
	maps.Copy(defaults, eval.DefaultPrompts())
	names := make([]string, 0, len(defaults))
	for name := range defaults {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		_, err := api.GetPrompt(ctx, name, "latest")
		switch {
		case err == nil:
			fmt.Printf("%s: уже есть, не трогаю\n", name)
			continue
		case !observability.IsNotFound(err):
			return err
		}
		v, err := api.CreatePrompt(ctx, observability.NewPrompt{
			Name: name, Prompt: defaults[name], Labels: []string{"production"},
			CommitMessage: "Начальная версия из кода",
		})
		if err != nil {
			return err
		}
		fmt.Printf("%s: создана версия %d, метки %v\n", name, v.Version, v.Labels)
	}
	return nil
}

func show(ctx context.Context, api *observability.LangfuseAPI, args []string) error {
	if len(args) == 0 {
		usage()
	}
	fs := flag.NewFlagSet("show", flag.ExitOnError)
	label := fs.String("label", "production", "метка версии")
	fs.Parse(args[1:])
	v, err := api.GetPrompt(ctx, args[0], *label)
	if err != nil {
		return err
	}
	fmt.Printf("# %s, версия %d, метки %v\n# %s\n\n%s\n", v.Name, v.Version, v.Labels, v.CommitMessage, v.Prompt)
	return nil
}

func push(ctx context.Context, api *observability.LangfuseAPI, args []string) error {
	if len(args) == 0 {
		usage()
	}
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	file := fs.String("file", "", "файл с текстом промпта")
	label := fs.String("label", "", "метка новой версии (например staging или production); пусто — только latest")
	msg := fs.String("m", "", "описание изменений")
	fs.Parse(args[1:])
	if *file == "" {
		return errors.New("push: нужен -file")
	}
	text, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var labels []string
	if *label != "" {
		labels = []string{*label}
	}
	v, err := api.CreatePrompt(ctx, observability.NewPrompt{
		Name: args[0], Prompt: strings.TrimRight(string(text), "\n"), Labels: labels, CommitMessage: *msg,
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s: создана версия %d, метки %v\n", v.Name, v.Version, v.Labels)
	return nil
}

// label ставит метки на версию: метка снимается с версии, где была раньше.
func label(ctx context.Context, api *observability.LangfuseAPI, args []string) error {
	if len(args) < 3 {
		usage()
	}
	version, err := strconv.Atoi(args[1])
	if err != nil || version < 1 {
		return fmt.Errorf("label: версия должна быть числом, получено %q", args[1])
	}
	if slices.Contains(args[2:], "latest") {
		return errors.New("label: метку latest Langfuse ставит сам")
	}
	v, err := api.AddPromptLabels(ctx, args[0], version, args[2:])
	if err != nil {
		return err
	}
	fmt.Printf("%s: версия %d, метки %v\n", v.Name, v.Version, v.Labels)
	return nil
}
