// Команда smoke проверяет, что модель отвечает, а трейс доходит до Langfuse.
//
//	go run ./cmd/smoke "Как сбросить пароль?"
//	go run ./cmd/smoke -stream "Как сбросить пароль?"
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/config"
	"service-desk-agent/internal/llm"
	"service-desk-agent/internal/observability"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (err error) {
	ctx := context.Background()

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

	cm, err := llm.NewChatModel(ctx, cfg.LLM)
	if err != nil {
		return err
	}

	chain, err := compose.NewChain[[]*schema.Message, *schema.Message]().
		AppendChatModel(cm).
		Compile(ctx)
	if err != nil {
		return fmt.Errorf("compile chain: %w", err)
	}

	stream := flag.Bool("stream", false, "получать ответ потоком")
	flag.Parse()

	question := "Привет! Ответь одной фразой: ты работаешь?"
	if flag.NArg() > 0 {
		question = strings.Join(flag.Args(), " ")
	}

	traceID := observability.NewTraceID()
	fmt.Printf("Trace ID: %s\n", traceID)

	ctx = tracer.StartTrace(ctx,
		langfuse.WithID(traceID),
		langfuse.WithName("smoke"),
		langfuse.WithSessionID("smoke-"+traceID[:8]),
		langfuse.WithUserID("smoke-test"),
		langfuse.WithInput(question),
	)

	input := []*schema.Message{
		schema.SystemMessage("Ты агент первой линии техподдержки. Отвечай кратко и по-русски."),
		schema.UserMessage(question),
	}
	var resp *schema.Message
	if *stream {
		resp, err = invokeStream(ctx, chain, input)
	} else {
		resp, err = chain.Invoke(ctx, input)
	}
	if err != nil {
		tracer.EndTrace(ctx, "error: "+err.Error())
		return fmt.Errorf("invoke model: %w", err)
	}
	tracer.EndTrace(ctx, resp.Content)

	fmt.Printf("Модель:   %s\n", cfg.LLM.Model)
	fmt.Printf("Режим:    stream=%v\n", *stream)
	fmt.Printf("Мысли:    %d символов\n", len([]rune(resp.ReasoningContent)))
	fmt.Printf("Ответ:    %s\n", resp.Content)
	if u := resp.ResponseMeta; u != nil && u.Usage != nil {
		fmt.Printf("Токены:   %d (prompt) + %d (completion)\n", u.Usage.PromptTokens, u.Usage.CompletionTokens)
	}
	return nil
}

// invokeStream читает ответ потоком и собирает чанки в одно сообщение.
func invokeStream(ctx context.Context, chain compose.Runnable[[]*schema.Message, *schema.Message], input []*schema.Message) (*schema.Message, error) {
	sr, err := chain.Stream(ctx, input)
	if err != nil {
		return nil, err
	}
	defer sr.Close()

	var chunks []*schema.Message
	for {
		chunk, err := sr.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
	}
	return schema.ConcatMessages(chunks)
}
