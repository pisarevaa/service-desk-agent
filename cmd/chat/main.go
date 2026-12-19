// Команда chat — консольный чат с агентом.
//
//	go run ./cmd/chat                                   # интерактивно, пустая строка или Ctrl+D — выход
//	go run ./cmd/chat -m "Не работает VPN" -m "Создай заявку"   # сценарий из нескольких сообщений
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"service-desk-agent/internal/app"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/session"
)

type messages []string

func (m *messages) String() string     { return strings.Join(*m, " | ") }
func (m *messages) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	var script messages
	user := flag.String("user", "demo-user", "пользователь")
	sessionID := flag.String("session", "", "ID сессии (по умолчанию новый)")
	verbose := flag.Bool("v", true, "показывать классификацию и вызовы инструментов")
	flag.Var(&script, "m", "сообщение (можно несколько раз)")
	flag.Parse()

	if *sessionID == "" {
		*sessionID = "cli-" + observability.NewTraceID()[:8]
	}
	if err := run(*user, *sessionID, script, *verbose); err != nil {
		log.Fatal(err)
	}
}

func run(user, sessionID string, script []string, verbose bool) error {
	ctx := context.Background()
	a, err := app.New(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err := a.Close(); err != nil {
			log.Print(err)
		}
	}()

	s := session.Info{UserID: user, SessionID: sessionID}
	fmt.Printf("Пользователь: %s, сессия: %s\n\n", user, sessionID)

	ask := func(text string) error {
		start := time.Now()
		reply, err := a.Agent.Handle(ctx, s, text)
		if err != nil {
			return err
		}
		if verbose {
			c := reply.Classification
			fmt.Printf("  [классификация] %s / %s / %s / %s %s\n", c.Intent, c.Category, c.Priority, c.Sentiment, c.Error)
			for _, tc := range reply.ToolCalls {
				fmt.Printf("  [инструмент] %s %s\n", tc.Name, tc.Arguments)
			}
			fmt.Printf("  [trace] %s, %s\n", reply.TraceID, time.Since(start).Round(100*time.Millisecond))
		}
		fmt.Printf("Агент: %s\n\n", reply.Text)
		return nil
	}

	if len(script) > 0 {
		for _, text := range script {
			fmt.Printf("Вы: %s\n", text)
			if err := ask(text); err != nil {
				return err
			}
		}
		return nil
	}

	in := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("Вы: ")
		if !in.Scan() {
			return in.Err()
		}
		text := strings.TrimSpace(in.Text())
		if text == "" {
			return nil
		}
		if err := ask(text); err != nil {
			return err
		}
	}
}
