package observability

import (
	"context"

	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// PromptRef — версия промпта из Langfuse, по которой построены сообщения для модели.
type PromptRef struct {
	Name    string
	Version int // 0 — локальный промпт из кода, в Langfuse его нет
}

type promptRefKey struct{}

// WithPrompt помечает context: вызовы модели внутри него построены по промпту ref.
// Обработчик promptLinker свяжет такие генерации с версией промпта в Langfuse.
func WithPrompt(ctx context.Context, ref PromptRef) context.Context {
	return context.WithValue(ctx, promptRefKey{}, ref)
}

// PromptFrom возвращает промпт, которым помечен context.
func PromptFrom(ctx context.Context) (PromptRef, bool) {
	ref, ok := ctx.Value(promptRefKey{}).(PromptRef)
	return ref, ok
}

// Атрибуты, по которым Langfuse связывает генерацию с версией промпта
// (https://langfuse.com/integrations/native/opentelemetry).
const (
	attrPromptName    = "langfuse.observation.prompt.name"
	attrPromptVersion = "langfuse.observation.prompt.version"
)

// newPromptLinker — callback-обработчик Eino, который дописывает версию промпта в span генерации.
// Обработчик Langfuse из eino-ext этого не умеет. Eino вызывает OnStart в обратном порядке
// регистрации, поэтому этот обработчик регистрируется перед обработчиком Langfuse:
// к его OnStart в context уже лежит открытый span генерации.
func newPromptLinker() callbacks.Handler {
	return callbacks.NewHandlerBuilder().
		OnStartFn(func(ctx context.Context, info *callbacks.RunInfo, _ callbacks.CallbackInput) context.Context {
			if info == nil || info.Component != components.ComponentOfChatModel {
				return ctx
			}
			ref, ok := PromptFrom(ctx)
			if !ok || ref.Name == "" || ref.Version <= 0 {
				return ctx
			}
			if span := trace.SpanFromContext(ctx); span.IsRecording() {
				span.SetAttributes(
					attribute.String(attrPromptName, ref.Name),
					attribute.Int(attrPromptVersion, ref.Version),
				)
			}
			return ctx
		}).
		Build()
}
