package observability

import (
	"context"
	"sync"
	"testing"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type captureExporter struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (e *captureExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.spans = append(e.spans, spans...)
	return nil
}

func (e *captureExporter) Shutdown(context.Context) error { return nil }

type echoModel struct{}

func (echoModel) Generate(_ context.Context, in []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("ok", nil), nil
}

func (echoModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	panic("not used")
}

// Проверяет на настоящем обработчике Langfuse, что версия промпта попадает в span генерации,
// то есть обработчики зарегистрированы в правильном порядке.
func TestPromptLinkedToGeneration(t *testing.T) {
	ctx := context.Background()
	exp := &captureExporter{}
	handler, err := langfuse.NewHandler(ctx, &langfuse.Config{SpanExporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	// Как в SetupLangfuse. Глобальные обработчики в этом пакете больше никто не регистрирует.
	callbacks.AppendGlobalHandlers(newPromptLinker(), handler)

	chain, err := compose.NewChain[[]*schema.Message, *schema.Message]().
		AppendChatModel(echoModel{}).
		Compile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []*schema.Message{schema.UserMessage("привет")}

	linked := handler.StartTrace(ctx, langfuse.WithID(NewTraceID()), langfuse.WithName("linked"))
	if _, err := chain.Invoke(WithPrompt(linked, PromptRef{Name: "support-agent-system", Version: 7}), msgs); err != nil {
		t.Fatal(err)
	}
	handler.EndTrace(linked, "")

	plain := handler.StartTrace(ctx, langfuse.WithID(NewTraceID()), langfuse.WithName("plain"))
	if _, err := chain.Invoke(WithPrompt(plain, PromptRef{Name: "local", Version: 0}), msgs); err != nil {
		t.Fatal(err)
	}
	handler.EndTrace(plain, "")

	if err := handler.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	roots := map[string]string{} // trace id → имя корня
	type gen struct {
		trace   string
		name    string
		version int64
	}
	var gens []gen
	for _, s := range exp.spans {
		attrs := map[string]any{}
		for _, a := range s.Attributes() {
			attrs[string(a.Key)] = a.Value.AsInterface()
		}
		tid := s.SpanContext().TraceID().String()
		if !s.Parent().IsValid() {
			roots[tid] = s.Name()
		}
		if attrs["langfuse.observation.type"] == "generation" {
			g := gen{trace: tid}
			g.name, _ = attrs[attrPromptName].(string)
			g.version, _ = attrs[attrPromptVersion].(int64)
			gens = append(gens, g)
		}
	}
	if len(gens) != 2 {
		t.Fatalf("want 2 generations, got %d (spans: %d)", len(gens), len(exp.spans))
	}
	for _, g := range gens {
		switch roots[g.trace] {
		case "linked":
			if g.name != "support-agent-system" || g.version != 7 {
				t.Errorf("linked generation: prompt %q v%d", g.name, g.version)
			}
		case "plain":
			if g.name != "" || g.version != 0 {
				t.Errorf("local prompt must not be linked: %q v%d", g.name, g.version)
			}
		default:
			t.Errorf("generation in unknown trace %q", roots[g.trace])
		}
	}
}
