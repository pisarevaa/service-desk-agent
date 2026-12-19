package observability

import (
	"context"
	"maps"
	"slices"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// ExperimentEnvironment — environment трейсов прогонов оценки: в Langfuse их легко
// отделить от трейсов настоящих пользователей.
const ExperimentEnvironment = "experiment"

// Experiment — прогон датасета (experiment run в Langfuse).
//
// В Langfuse v4 трейсы привязываются к эксперименту не через dataset-run-items API
// (он устарел), а OTel-атрибутами langfuse.experiment.* на span трейса:
// https://langfuse.com/integrations/native/opentelemetry/experiments
type Experiment struct {
	ID          string // уникален для прогона
	Name        string // уникально для прогона, видно в списке экспериментов
	DatasetID   string // Dataset.id из Langfuse
	Description string
	Metadata    map[string]string // например версии промптов
}

// ExperimentItem — элемент датасета, для которого строится трейс.
type ExperimentItem struct {
	ID             string // DatasetItem.id
	ExpectedOutput string // JSON
	Metadata       map[string]string
}

type experimentKey struct{}

type experimentState struct {
	exp    Experiment
	item   *ExperimentItem
	rootID string
}

// WithExperiment помечает context прогоном оценки без элемента датасета (например,
// подготовительные реплики диалога): трейсы получат environment experiment,
// но не попадут в эксперимент как элементы.
func WithExperiment(ctx context.Context, exp Experiment) context.Context {
	return context.WithValue(ctx, experimentKey{}, &experimentState{exp: exp})
}

// WithExperimentItem помечает context элементом эксперимента: трейс, начатый внутри,
// станет трейсом этого элемента в Langfuse.
func WithExperimentItem(ctx context.Context, exp Experiment, item ExperimentItem) context.Context {
	return context.WithValue(ctx, experimentKey{}, &experimentState{exp: exp, item: &item})
}

// ExperimentTraceOptions — опции StartTrace для трейса внутри прогона оценки.
func ExperimentTraceOptions(ctx context.Context) []langfuse.TraceOption {
	if _, ok := ctx.Value(experimentKey{}).(*experimentState); !ok {
		return nil
	}
	return []langfuse.TraceOption{langfuse.WithEnvironment(ExperimentEnvironment)}
}

// MarkExperimentRoot вызывается сразу после StartTrace: записывает в корневой span
// атрибуты элемента эксперимента и запоминает его ID для дочерних span.
// Без элемента эксперимента в context ничего не делает.
func MarkExperimentRoot(ctx context.Context) context.Context {
	st, ok := ctx.Value(experimentKey{}).(*experimentState)
	if !ok || st.item == nil {
		return ctx
	}
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return ctx
	}
	marked := &experimentState{exp: st.exp, item: st.item, rootID: span.SpanContext().SpanID().String()}

	attrs := marked.attributes()
	if st.exp.Description != "" {
		attrs = append(attrs, attribute.String("langfuse.experiment.description", st.exp.Description))
	}
	if st.item.ExpectedOutput != "" {
		attrs = append(attrs, attribute.String("langfuse.experiment.item.expected_output", st.item.ExpectedOutput))
	}
	for _, k := range slices.Sorted(maps.Keys(st.item.Metadata)) {
		attrs = append(attrs, attribute.String("langfuse.experiment.item.metadata."+k, st.item.Metadata[k]))
	}
	span.SetAttributes(attrs...)
	return context.WithValue(ctx, experimentKey{}, marked)
}

// RootObservationID — ID корневого наблюдения трейса в context (span ID), "" если трейса нет.
func RootObservationID(ctx context.Context) string {
	sc := trace.SpanFromContext(ctx).SpanContext()
	if !sc.HasSpanID() {
		return ""
	}
	return sc.SpanID().String()
}

// attributes — атрибуты эксперимента и элемента, которые нужны на каждом span трейса элемента.
func (st *experimentState) attributes() []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("langfuse.experiment.id", st.exp.ID),
		attribute.String("langfuse.experiment.name", st.exp.Name),
		attribute.String("langfuse.experiment.item.id", st.item.ID),
		attribute.String("langfuse.experiment.item.root_observation_id", st.rootID),
	}
	if st.exp.DatasetID != "" {
		attrs = append(attrs, attribute.String("langfuse.experiment.dataset.id", st.exp.DatasetID))
	}
	for _, k := range slices.Sorted(maps.Keys(st.exp.Metadata)) {
		attrs = append(attrs, attribute.String("langfuse.experiment.metadata."+k, st.exp.Metadata[k]))
	}
	return attrs
}

// experimentAttributes — атрибуты для дочернего span, если он внутри размеченного трейса элемента.
func experimentAttributes(ctx context.Context) []attribute.KeyValue {
	st, ok := ctx.Value(experimentKey{}).(*experimentState)
	if !ok || st.item == nil || st.rootID == "" {
		return nil
	}
	return st.attributes()
}
