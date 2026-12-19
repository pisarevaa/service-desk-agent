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

// newSpanEnricher — callback-обработчик Eino, который дописывает в span, созданный обработчиком
// Langfuse, то, чего тот не умеет: версию промпта у генерации и атрибуты эксперимента у всех span
// трейса элемента датасета. Eino вызывает OnStart в обратном порядке регистрации, поэтому этот
// обработчик регистрируется перед обработчиком Langfuse: к его OnStart в context уже лежит
// открытый span компонента.
func newSpanEnricher() callbacks.Handler {
	return callbacks.NewHandlerBuilder().
		OnStartFn(func(ctx context.Context, info *callbacks.RunInfo, _ callbacks.CallbackInput) context.Context {
			span := trace.SpanFromContext(ctx)
			if !span.IsRecording() {
				return ctx
			}
			attrs := experimentAttributes(ctx)
			if info != nil && info.Component == components.ComponentOfChatModel {
				if ref, ok := PromptFrom(ctx); ok && ref.Name != "" && ref.Version > 0 {
					attrs = append(attrs,
						attribute.String(attrPromptName, ref.Name),
						attribute.Int(attrPromptVersion, ref.Version))
				}
			}
			if len(attrs) > 0 {
				span.SetAttributes(attrs...)
			}
			return ctx
		}).
		Build()
}
