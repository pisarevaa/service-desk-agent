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

// Обработчики Eino глобальные, поэтому настоящий обработчик Langfuse с экспортером в память
// создается один раз на все тесты пакета — так же, как в SetupLangfuse.
var (
	setupOnce sync.Once
	testLF    *langfuse.CallbackHandler
	testExp   = &captureExporter{}
)

func setup(t *testing.T) (*langfuse.CallbackHandler, compose.Runnable[[]*schema.Message, *schema.Message]) {
	t.Helper()
	setupOnce.Do(func() {
		h, err := langfuse.NewHandler(context.Background(), &langfuse.Config{SpanExporter: testExp})
		if err != nil {
			t.Fatal(err)
		}
		testLF = h
		callbacks.AppendGlobalHandlers(newSpanEnricher(), h)
	})
	chain, err := compose.NewChain[[]*schema.Message, *schema.Message]().AppendChatModel(echoModel{}).Compile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return testLF, chain
}

type span struct {
	name   string
	id     string
	parent string
	attrs  map[string]any
}

// traceSpans возвращает span трейса с корнем rootName после выгрузки.
func traceSpans(t *testing.T, h *langfuse.CallbackHandler, rootName string) []span {
	t.Helper()
	if err := h.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	testExp.mu.Lock()
	defer testExp.mu.Unlock()
	byTrace := map[string][]span{}
	rootTrace := ""
	for _, s := range testExp.spans {
		sp := span{name: s.Name(), id: s.SpanContext().SpanID().String(), attrs: map[string]any{}}
		if s.Parent().IsValid() {
			sp.parent = s.Parent().SpanID().String()
		}
		for _, a := range s.Attributes() {
			sp.attrs[string(a.Key)] = a.Value.AsInterface()
		}
		tid := s.SpanContext().TraceID().String()
		byTrace[tid] = append(byTrace[tid], sp)
		if sp.parent == "" && sp.name == rootName {
			rootTrace = tid
		}
	}
	if rootTrace == "" {
		t.Fatalf("trace %q not exported", rootName)
	}
	return byTrace[rootTrace]
}

func generation(t *testing.T, spans []span) span {
	t.Helper()
	for _, s := range spans {
		if s.attrs["langfuse.observation.type"] == "generation" {
			return s
		}
	}
	t.Fatal("no generation span")
	return span{}
}

// Версия промпта попадает в span генерации, то есть обработчики зарегистрированы
// в правильном порядке (при обратном порядке тест падает).
func TestPromptLinkedToGeneration(t *testing.T) {
	h, chain := setup(t)
	msgs := []*schema.Message{schema.UserMessage("привет")}

	linked := h.StartTrace(context.Background(), langfuse.WithID(NewTraceID()), langfuse.WithName("linked"))
	if _, err := chain.Invoke(WithPrompt(linked, PromptRef{Name: "support-agent-system", Version: 7}), msgs); err != nil {
		t.Fatal(err)
	}
	h.EndTrace(linked, "")

	plain := h.StartTrace(context.Background(), langfuse.WithID(NewTraceID()), langfuse.WithName("plain"))
	if _, err := chain.Invoke(WithPrompt(plain, PromptRef{Name: "local", Version: 0}), msgs); err != nil {
		t.Fatal(err)
	}
	h.EndTrace(plain, "")

	g := generation(t, traceSpans(t, h, "linked"))
	if g.attrs[attrPromptName] != "support-agent-system" || g.attrs[attrPromptVersion] != int64(7) {
		t.Errorf("linked generation: %v %v", g.attrs[attrPromptName], g.attrs[attrPromptVersion])
	}
	g = generation(t, traceSpans(t, h, "plain"))
	if _, ok := g.attrs[attrPromptName]; ok {
		t.Error("local prompt (version 0) must not be linked")
	}
}

func TestExperimentAttributes(t *testing.T) {
	h, chain := setup(t)
	exp := Experiment{ID: "exp-1", Name: "v1 run", DatasetID: "ds-1", Description: "проверка",
		Metadata: map[string]string{"prompt_label": "production"}}
	item := ExperimentItem{ID: "item-1", ExpectedOutput: `{"tools":["search_kb"]}`,
		Metadata: map[string]string{"group": "kb"}}
	msgs := []*schema.Message{schema.UserMessage("привет")}

	ctx := WithExperimentItem(context.Background(), exp, item)
	opts := append([]langfuse.TraceOption{langfuse.WithID(NewTraceID()), langfuse.WithName("exp-item")},
		ExperimentTraceOptions(ctx)...)
	ctx = MarkExperimentRoot(h.StartTrace(ctx, opts...))
	rootID := RootObservationID(ctx)
	if _, err := chain.Invoke(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	h.EndTrace(ctx, "ok")

	// Подготовительная реплика: только environment, без атрибутов элемента.
	setupCtx := WithExperiment(context.Background(), exp)
	setupCtx = MarkExperimentRoot(h.StartTrace(setupCtx, append([]langfuse.TraceOption{
		langfuse.WithID(NewTraceID()), langfuse.WithName("exp-setup")}, ExperimentTraceOptions(setupCtx)...)...))
	if _, err := chain.Invoke(setupCtx, msgs); err != nil {
		t.Fatal(err)
	}
	h.EndTrace(setupCtx, "")

	spans := traceSpans(t, h, "exp-item")
	if len(spans) < 2 {
		t.Fatalf("want root and children, got %d spans", len(spans))
	}
	for _, s := range spans {
		for k, want := range map[string]any{
			"langfuse.experiment.id":                       "exp-1",
			"langfuse.experiment.name":                     "v1 run",
			"langfuse.experiment.dataset.id":               "ds-1",
			"langfuse.experiment.metadata.prompt_label":    "production",
			"langfuse.experiment.item.id":                  "item-1",
			"langfuse.experiment.item.root_observation_id": rootID,
		} {
			if s.attrs[k] != want {
				t.Errorf("span %s: %s = %v, want %v", s.name, k, s.attrs[k], want)
			}
		}
		if s.parent == "" {
			if s.id != rootID {
				t.Errorf("root id %s, RootObservationID %s", s.id, rootID)
			}
			if s.attrs["langfuse.experiment.item.expected_output"] != item.ExpectedOutput ||
				s.attrs["langfuse.experiment.item.metadata.group"] != "kb" ||
				s.attrs["langfuse.experiment.description"] != "проверка" ||
				s.attrs["langfuse.environment"] != ExperimentEnvironment {
				t.Errorf("root attrs: %v", s.attrs)
			}
		}
	}

	for _, s := range traceSpans(t, h, "exp-setup") {
		if _, ok := s.attrs["langfuse.experiment.id"]; ok {
			t.Errorf("setup span %s has experiment attrs", s.name)
		}
		if s.parent == "" && s.attrs["langfuse.environment"] != ExperimentEnvironment {
			t.Errorf("setup root environment: %v", s.attrs["langfuse.environment"])
		}
	}
}
