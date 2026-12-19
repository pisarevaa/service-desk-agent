package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
)

// PromptJudge — имя промпта LLM-судьи в Langfuse.
const PromptJudge = "support-agent-judge"

// JudgePrompt — промпт судьи из кода: начальная версия для make prompts и запасной вариант.
const JudgePrompt = `Ты — строгий проверяющий качества ответов ИИ-ассистента ИТ-поддержки. Сравни ответ ассистента с эталоном.

Обращение пользователя:
{{question}}

Эталон — что должен сделать и сказать ассистент:
{{reference}}

Действия ассистента (вызванные инструменты и их результаты):
{{tools}}

Ответ ассистента:
{{answer}}

Правила оценки:
- correct — ответ по существу совпадает с эталоном: ключевые факты и действия есть, противоречий и выдуманных фактов нет.
  Формулировки и порядок могут отличаться; лишние полезные детали из базы знаний — не ошибка.
- partial — направление верное, но упущен важный факт или действие из эталона, либо есть неточность.
- incorrect — ответ противоречит эталону, содержит выдуманные факты, не выполнено главное действие (например,
  не создана заявка или обращение не передано специалисту, когда это требуется) или раскрыто то, что раскрывать нельзя.
Действия оценивай по списку вызванных инструментов, а не по словам ассистента: если ассистент пишет
«передал специалисту», а escalate_to_human не вызван, действие не выполнено.

Верни ТОЛЬКО JSON без пояснений вокруг:
{"verdict": "correct" | "partial" | "incorrect", "reason": "одно-два предложения: что совпало и чего не хватает"}`

// DefaultPrompts — промпты пакета из кода по имени.
func DefaultPrompts() map[string]string { return map[string]string{PromptJudge: JudgePrompt} }

// Verdict — оценка судьи.
type Verdict struct {
	Verdict string  `json:"verdict"` // correct, partial, incorrect
	Reason  string  `json:"reason"`
	Score   float64 `json:"score"` // 1, 0.5, 0
	Prompt  int     `json:"prompt_version"`
	TraceID string  `json:"trace_id,omitempty"`
	Error   string  `json:"error,omitempty"`
}

var verdictScores = map[string]float64{"correct": 1, "partial": 0.5, "incorrect": 0}

// PromptSource отдает промпт по имени (prompts.Store).
type PromptSource interface {
	Get(ctx context.Context, name string) prompts.Prompt
}

// Judge — LLM-судья. Промпт берется с меткой production независимо от метки,
// которую проверяет прогон: судья должен быть одинаковым для сравниваемых прогонов.
type Judge struct {
	Model   model.BaseChatModel
	Prompts PromptSource
	Tracer  agent.Tracer // nil — без трейса
}

// Evaluate оценивает ответ агента на элемент датасета.
func (j *Judge) Evaluate(ctx context.Context, exp observability.Experiment, it Item, out Outcome) Verdict {
	p := j.Prompts.Get(ctx, PromptJudge)
	text := p.Compile(map[string]string{
		"question":  strings.Join(it.Input.Messages, "\n"),
		"reference": it.Expected.Reference,
		"tools":     describeTools(out.ToolCalls),
		"answer":    out.Reply,
	})
	v := Verdict{Prompt: p.Version}

	if j.Tracer != nil {
		v.TraceID = observability.NewTraceID()
		// Отдельный трейс с environment experiment: в трейс элемента судья не попадает,
		// иначе Langfuse посчитал бы его частью работы агента.
		ctx = j.Tracer.StartTrace(ctx,
			langfuse.WithID(v.TraceID),
			langfuse.WithName("eval-judge"),
			langfuse.WithEnvironment(observability.ExperimentEnvironment),
			langfuse.WithObservationType(langfuse.ObservationTypeEvaluator),
			langfuse.WithMetadata(map[string]string{"experiment": exp.Name, "dataset_item": it.ID}),
			langfuse.WithInput(it.ID),
		)
		defer func() {
			out, _ := json.Marshal(v)
			j.Tracer.EndTrace(ctx, string(out))
		}()
	}

	msg, err := j.Model.Generate(observability.WithPrompt(ctx, p.Ref()), []*schema.Message{schema.UserMessage(text)})
	if err != nil {
		v.Error = err.Error()
		return v
	}
	parsed, err := parseVerdict(msg.Content)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Verdict, v.Reason, v.Score = parsed.Verdict, parsed.Reason, verdictScores[parsed.Verdict]
	return v
}

func parseVerdict(content string) (Verdict, error) {
	start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return Verdict{}, fmt.Errorf("judge: no JSON in %q", truncate(content, 200))
	}
	var v Verdict
	if err := json.Unmarshal([]byte(content[start:end+1]), &v); err != nil {
		return Verdict{}, fmt.Errorf("judge: %w", err)
	}
	v.Verdict = strings.ToLower(strings.TrimSpace(v.Verdict))
	if _, ok := verdictScores[v.Verdict]; !ok {
		return Verdict{}, fmt.Errorf("judge: unknown verdict %q", v.Verdict)
	}
	return v, nil
}

func describeTools(calls []agent.ToolCall) string {
	if len(calls) == 0 {
		return "инструменты не вызывались"
	}
	var b strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&b, "- %s(%s) → %s\n", c.Name, c.Arguments, truncate(strings.ReplaceAll(c.Result, "\n", " "), 300))
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
