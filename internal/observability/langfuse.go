// Package observability подключает трейсинг Eino в Langfuse.
//
// Используется callbacks/langfuse/v2 из eino-ext: он отправляет трейсы через
// OpenTelemetry (POST /api/public/otel/v1/traces), как требует Langfuse v4.
// Старый callbacks/langfuse (v1) пишет в /api/public/ingestion, а Langfuse v4
// принимает там только scores.
package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/callbacks"

	"service-desk-agent/internal/config"
)

// Tracer — Langfuse handler, зарегистрированный как глобальный callback Eino.
// StartTrace / EndTrace создают корневое наблюдение запроса, все вызовы
// компонентов Eino внутри него становятся дочерними.
type Tracer = langfuse.CallbackHandler

// SetupLangfuse создает handler и регистрирует его глобально.
// Перед завершением программы нужно вызвать Shutdown, иначе последние
// спаны не уйдут в Langfuse.
func SetupLangfuse(ctx context.Context, cfg config.LangfuseConfig) (*Tracer, error) {
	handler, err := langfuse.NewHandler(ctx, &langfuse.Config{
		Host:        cfg.Host,
		PublicKey:   cfg.PublicKey,
		SecretKey:   cfg.SecretKey,
		ServiceName: "service-desk-agent",
		Release:     cfg.Release,
		// Убирает служебные узлы ADK (ReAct, Init, Lambda) под наблюдением агента:
		// в трейсе остаются агент, вызовы модели и инструменты.
		CollapseAgentInternalSpans: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create langfuse handler: %w", err)
	}
	// Порядок важен: Eino вызывает OnStart с конца списка, и связке с промптом
	// нужен span генерации, который создает обработчик Langfuse.
	callbacks.AppendGlobalHandlers(newPromptLinker(), handler)
	return handler, nil
}

// NewTraceID возвращает ID трейса в формате OpenTelemetry (32 hex-символа).
// Свой ID нужен, чтобы потом привязать к трейсу score или dataset run item.
func NewTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
