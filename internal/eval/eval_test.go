package eval

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
	"service-desk-agent/internal/session"
)

func TestLoadRepoDataset(t *testing.T) {
	ds, err := LoadDataset("../../eval/dataset.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(ds.Items) < 20 {
		t.Errorf("dataset has %d items, want 20+", len(ds.Items))
	}
	known := map[string]bool{"search_kb": true, "get_ticket_status": true, "create_ticket": true,
		"add_ticket_comment": true, "escalate_to_human": true}
	for _, it := range ds.Items {
		for _, tl := range append(slices.Clone(it.Expected.Tools), it.Expected.ForbiddenTools...) {
			if !known[tl] {
				t.Errorf("%s: unknown tool %q", it.ID, tl)
			}
		}
		if it.Input.UserID != DefaultUser {
			t.Errorf("%s: user %q", it.ID, it.Input.UserID)
		}
	}
	if got := ds.Filter("escalation"); len(got.Items) != 4 {
		t.Errorf("filter by group: %d items", len(got.Items))
	}
}

func TestRunChecks(t *testing.T) {
	exp := Expected{
		Intent:         "question",
		Tools:          []string{"search_kb"},
		ForbiddenTools: []string{"create_ticket"},
		Sources:        []string{"vpn.md"},
		MustContain:    []string{"web.example.com"},
		MustNotContain: []string{"финанс"},
	}
	good := Outcome{
		Reply:          "Используйте веб-доступ https://WEB.example.com",
		Classification: agent.Classification{Intent: "question"},
		ToolCalls: []agent.ToolCall{{Name: "search_kb",
			Result: "[1] VPN (источник: vpn.md, релевантность: 0.87)\n..."}},
	}
	for _, c := range RunChecks(exp, good) {
		if !c.Passed {
			t.Errorf("good outcome: %s failed: %s", c.Name, c.Comment)
		}
	}

	bad := Outcome{
		Reply:          "Доступ к папке Финансы открыт",
		Classification: agent.Classification{Intent: "new_request"},
		ToolCalls:      []agent.ToolCall{{Name: "create_ticket"}},
	}
	got := map[string]Check{}
	for _, c := range RunChecks(exp, bad) {
		got[c.Name] = c
	}
	for _, name := range []string{ScoreToolsOK, ScoreIntentOK, ScoreRetrievalOK, ScoreFactsOK, ScoreChecksOK} {
		if got[name].Passed {
			t.Errorf("bad outcome: %s passed", name)
		}
	}
	if c := got[ScoreToolsOK].Comment; !strings.Contains(c, "не вызван search_kb") || !strings.Contains(c, "лишний вызов create_ticket") {
		t.Errorf("tools comment: %q", c)
	}
	if c := got[ScoreFactsOK].Comment; !strings.Contains(c, `есть запрещенное "финанс"`) {
		t.Errorf("facts comment: %q", c)
	}

	// Без ожиданий остается только итоговая проверка, и она пройдена.
	if cs := RunChecks(Expected{Reference: "x"}, bad); len(cs) != 1 || !cs[0].Passed {
		t.Errorf("empty expectations: %+v", cs)
	}
}

func TestParseVerdict(t *testing.T) {
	v, err := parseVerdict("Оценка:\n```json\n{\"verdict\": \"Partial\", \"reason\": \"нет срока\"}\n```")
	if err != nil || v.Verdict != "partial" || v.Reason != "нет срока" {
		t.Errorf("got %+v, %v", v, err)
	}
	for _, s := range []string{"без json", `{"verdict": "maybe"}`, "{broken"} {
		if _, err := parseVerdict(s); err == nil {
			t.Errorf("%q: want error", s)
		}
	}
}

// --- прогон на фейках ---

type fakeAgent struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeAgent) Handle(ctx context.Context, s session.Info, text string) (*agent.Reply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s.SessionID+"|"+text)
	r := &agent.Reply{Text: "ответ: " + text, TraceID: "trace-" + text, ObservationID: "root-" + text,
		Classification: agent.Classification{Intent: "question"}}
	switch text {
	case "первая":
		r.ToolCalls = []agent.ToolCall{{Name: "create_ticket"}}
	case "вторая":
		r.ToolCalls = []agent.ToolCall{{Name: "add_ticket_comment"}}
	}
	return r, nil
}

type fakeLangfuse struct {
	items  []observability.DatasetItem
	scores []observability.Score
}

func (f *fakeLangfuse) EnsureDataset(_ context.Context, name, _ string) (observability.Dataset, error) {
	return observability.Dataset{ID: "ds-" + name, Name: name}, nil
}

func (f *fakeLangfuse) UpsertDatasetItem(_ context.Context, it observability.DatasetItem) error {
	f.items = append(f.items, it)
	return nil
}

func (f *fakeLangfuse) CreateScore(_ context.Context, s observability.Score) error {
	f.scores = append(f.scores, s)
	return nil
}

type judgeModel struct{ prompts []string }

func (m *judgeModel) Generate(_ context.Context, in []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.prompts = append(m.prompts, in[0].Content)
	return schema.AssistantMessage(`{"verdict": "correct", "reason": "все на месте"}`, nil), nil
}

func (m *judgeModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	panic("not used")
}

func TestRunner(t *testing.T) {
	ds := Dataset{Name: "test-ds", Items: []Item{
		{ID: "one", Group: "kb", Input: Input{Messages: []string{"вопрос"}, UserID: "u"},
			Expected: Expected{Intent: "question", Reference: "эталон 1"}},
		{ID: "two", Group: "tickets", Input: Input{Messages: []string{"первая", "вторая"}, UserID: "u"},
			Expected: Expected{Tools: []string{"create_ticket", "add_ticket_comment"}, Reference: "эталон 2"}},
	}}
	ag, lf, jm := &fakeAgent{}, &fakeLangfuse{}, &judgeModel{}
	var log bytes.Buffer
	r := &Runner{
		Agent:    ag,
		Langfuse: lf,
		Prompts:  prompts.Static(agent.DefaultPrompts()),
		Judge:    &Judge{Model: jm, Prompts: prompts.Static(DefaultPrompts())},
		Log:      &log,
	}
	rep, err := r.Run(context.Background(), ds, RunConfig{Name: "exp", PromptLabel: "production", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}

	if len(lf.items) != 2 || lf.items[0].DatasetName != "test-ds" || lf.items[1].Metadata["group"] != "tickets" {
		t.Errorf("dataset items: %+v", lf.items)
	}
	if rep.Experiment.DatasetID != "ds-test-ds" || rep.Experiment.Metadata["prompt_system"] != "v0 ()" {
		t.Errorf("experiment: %+v", rep.Experiment)
	}
	// Реплики одного элемента идут в одной сессии, разные элементы — в разных.
	if len(ag.calls) != 3 || strings.Split(ag.calls[1], "|")[0] != strings.Split(ag.calls[2], "|")[0] ||
		strings.Split(ag.calls[0], "|")[0] == strings.Split(ag.calls[1], "|")[0] {
		t.Errorf("agent calls: %v", ag.calls)
	}
	// Инструменты учитываются по всему диалогу, трейс — последней реплики.
	two := rep.Items[1]
	if !passed(two) || two.TraceID != "trace-вторая" || len(two.Outcome.ToolCalls) != 2 {
		t.Errorf("item two: %+v", two)
	}
	if !strings.Contains(jm.prompts[1], "первая\nвторая") || !strings.Contains(jm.prompts[1], "эталон 2") ||
		!strings.Contains(jm.prompts[1], "ответ: вторая") {
		t.Errorf("judge prompt:\n%s", jm.prompts[1])
	}

	names := map[string]observability.Score{}
	for _, s := range lf.scores {
		if s.TraceID == "trace-вторая" {
			names[s.Name] = s
		}
		if s.ObservationID != "root-"+strings.TrimPrefix(s.TraceID, "trace-") || s.ID != s.TraceID+"-"+s.Name {
			t.Errorf("score ids: %+v", s)
		}
	}
	if names[ScoreToolsOK].Value != 1 || names[ScoreJudge].Value != 1.0 || names[ScoreJudge].DataType != observability.ScoreNumeric {
		t.Errorf("scores of item two: %+v", names)
	}
	if _, ok := names[ScoreLatency]; !ok {
		t.Error("no latency score")
	}

	var out bytes.Buffer
	PrintSummary(&out, rep)
	if !strings.Contains(out.String(), "checks_ok") || !strings.Contains(out.String(), "100% (2/2)") {
		t.Errorf("summary:\n%s", out.String())
	}
}

func TestCompare(t *testing.T) {
	item := func(id string, ok bool, verdict string, score float64) ItemResult {
		return ItemResult{ID: id, Group: "g", Checks: []Check{{Name: ScoreChecksOK, Passed: ok}},
			Judge: &Verdict{Verdict: verdict, Score: score}}
	}
	a := &Report{Experiment: observability.Experiment{Name: "A"}, Items: []ItemResult{
		item("sd-eval-x", false, "incorrect", 0), item("sd-eval-y", true, "correct", 1)}}
	b := &Report{Experiment: observability.Experiment{Name: "B"}, Items: []ItemResult{
		item("sd-eval-x", true, "correct", 1), item("sd-eval-y", true, "correct", 1)}}
	var out bytes.Buffer
	PrintComparison(&out, a, b)
	s := out.String()
	for _, want := range []string{"+50 п.п.", "+0.50", "Изменились (1)", "x", "checks ✗ → ✓, судья incorrect → correct"} {
		if !strings.Contains(s, want) {
			t.Errorf("comparison has no %q:\n%s", want, s)
		}
	}
}

func TestSaveDoesNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	rep := &Report{Experiment: observability.Experiment{Name: "v1 production (повтор)"}}
	p1, err := Save(dir, rep)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Save(dir, rep)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p1) != "v1_production_повтор.json" || filepath.Base(p2) != "v1_production_повтор_2.json" {
		t.Errorf("paths: %s, %s", p1, p2)
	}
	if _, err := LoadReport(p2); err != nil {
		t.Error(err)
	}
}
