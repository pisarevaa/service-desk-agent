package eval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/session"
)

// Responder — агент (agent.Agent).
type Responder interface {
	Handle(ctx context.Context, s session.Info, text string) (*agent.Reply, error)
}

// LangfuseAPI — то, что раннеру нужно от Langfuse (observability.LangfuseAPI).
type LangfuseAPI interface {
	EnsureDataset(ctx context.Context, name, description string) (observability.Dataset, error)
	UpsertDatasetItem(ctx context.Context, item observability.DatasetItem) error
	CreateScore(ctx context.Context, s observability.Score) error
}

// Runner прогоняет датасет через агента как эксперимент Langfuse.
type Runner struct {
	Agent    Responder
	Judge    *Judge // nil — без LLM-судьи
	Langfuse LangfuseAPI
	Prompts  PromptSource // промпты агента: их версии попадают в метаданные эксперимента
	Log      io.Writer
}

// RunConfig — параметры прогона.
type RunConfig struct {
	Name        string // имя эксперимента, уникальное
	Description string
	PromptLabel string
	Model       string
}

// Report — результат прогона; сохраняется в eval/results/<имя>.json для сравнения.
type Report struct {
	Experiment  observability.Experiment `json:"experiment"`
	Dataset     string                   `json:"dataset"`
	PromptLabel string                   `json:"prompt_label"`
	Model       string                   `json:"model"`
	StartedAt   time.Time                `json:"started_at"`
	FinishedAt  time.Time                `json:"finished_at"`
	Items       []ItemResult             `json:"items"`
}

// ItemResult — результат одного элемента.
type ItemResult struct {
	ID            string   `json:"id"`
	Group         string   `json:"group"`
	Messages      []string `json:"messages"`
	Outcome       Outcome  `json:"outcome"`
	TraceID       string   `json:"trace_id"`
	ObservationID string   `json:"observation_id"`
	Checks        []Check  `json:"checks"`
	Judge         *Verdict `json:"judge,omitempty"`
	Latency       float64  `json:"latency_seconds"` // ответ на последнюю реплику
	Error         string   `json:"error,omitempty"`
}

// PushDataset загружает датасет в Langfuse (элементы обновляются по ID) и возвращает его.
func PushDataset(ctx context.Context, api LangfuseAPI, ds Dataset) (observability.Dataset, error) {
	info, err := api.EnsureDataset(ctx, ds.Name, ds.Description)
	if err != nil {
		return info, fmt.Errorf("dataset %s: %w", ds.Name, err)
	}
	for _, it := range ds.Items {
		err := api.UpsertDatasetItem(ctx, observability.DatasetItem{
			ID:             it.ID,
			DatasetName:    ds.Name,
			Input:          it.Input,
			ExpectedOutput: it.Expected,
			Metadata:       map[string]any{"group": it.Group},
		})
		if err != nil {
			return info, fmt.Errorf("dataset item %s: %w", it.ID, err)
		}
	}
	return info, nil
}

// Run загружает датасет в Langfuse и прогоняет каждый элемент через агента.
func (r *Runner) Run(ctx context.Context, ds Dataset, cfg RunConfig) (*Report, error) {
	info, err := PushDataset(ctx, r.Langfuse, ds)
	if err != nil {
		return nil, err
	}

	sys := r.Prompts.Get(ctx, agent.PromptSystem)
	cls := r.Prompts.Get(ctx, agent.PromptClassifier)
	exp := observability.Experiment{
		ID:          randomID(),
		Name:        cfg.Name,
		DatasetID:   info.ID,
		Description: cfg.Description,
		Metadata: map[string]string{
			"prompt_label":   cfg.PromptLabel,
			"prompt_system":  fmt.Sprintf("v%d (%s)", sys.Version, sys.Label),
			"prompt_classif": fmt.Sprintf("v%d (%s)", cls.Version, cls.Label),
			"model":          cfg.Model,
		},
	}
	rep := &Report{Experiment: exp, Dataset: ds.Name, PromptLabel: cfg.PromptLabel, Model: cfg.Model, StartedAt: time.Now()}
	r.logf("Эксперимент %q: %d элементов, промпт системы %s, классификатора %s\n",
		exp.Name, len(ds.Items), exp.Metadata["prompt_system"], exp.Metadata["prompt_classif"])

	for i, it := range ds.Items {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		res := r.runItem(ctx, exp, it, fmt.Sprintf("eval-%s-%02d", exp.ID[:8], i+1))
		rep.Items = append(rep.Items, res)
		r.logf("[%2d/%d] %s\n", i+1, len(ds.Items), res.line())
	}
	rep.FinishedAt = time.Now()
	return rep, nil
}

func (r *Runner) runItem(ctx context.Context, exp observability.Experiment, it Item, sessionID string) ItemResult {
	res := ItemResult{ID: it.ID, Group: it.Group, Messages: it.Input.Messages}
	s := session.Info{UserID: it.Input.UserID, SessionID: sessionID}
	msgs := it.Input.Messages

	// Подготовительные реплики — обычные трейсы с environment experiment.
	for _, text := range msgs[:len(msgs)-1] {
		reply, err := r.Agent.Handle(observability.WithExperiment(ctx, exp), s, text)
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.Outcome.ToolCalls = append(res.Outcome.ToolCalls, reply.ToolCalls...)
		res.Outcome.Corrections = append(res.Outcome.Corrections, reply.Corrections...)
	}

	expected, _ := json.Marshal(it.Expected)
	itemCtx := observability.WithExperimentItem(ctx, exp, observability.ExperimentItem{
		ID: it.ID, ExpectedOutput: string(expected), Metadata: map[string]string{"group": it.Group},
	})
	start := time.Now()
	reply, err := r.Agent.Handle(itemCtx, s, msgs[len(msgs)-1])
	res.Latency = time.Since(start).Seconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.TraceID, res.ObservationID = reply.TraceID, reply.ObservationID
	res.Outcome.Reply = reply.Text
	res.Outcome.Classification = reply.Classification
	res.Outcome.ToolCalls = append(res.Outcome.ToolCalls, reply.ToolCalls...)
	res.Outcome.Corrections = append(res.Outcome.Corrections, reply.Corrections...)

	res.Checks = RunChecks(it.Expected, res.Outcome)
	if r.Judge != nil {
		v := r.Judge.Evaluate(ctx, exp, it, res.Outcome)
		res.Judge = &v
	}
	r.sendScores(ctx, &res)
	return res
}

// sendScores пишет оценки в Langfuse на корневое наблюдение трейса элемента.
func (r *Runner) sendScores(ctx context.Context, res *ItemResult) {
	if res.TraceID == "" {
		return
	}
	now := time.Now()
	send := func(name string, value any, dataType, comment string) {
		err := r.Langfuse.CreateScore(ctx, observability.Score{
			ID:            observability.ScoreID(res.TraceID, name),
			TraceID:       res.TraceID,
			ObservationID: res.ObservationID,
			Name:          name,
			Value:         value,
			DataType:      dataType,
			Comment:       comment,
			Timestamp:     now,
		})
		if err != nil {
			r.logf("  score %s: %v\n", name, err)
		}
	}
	for _, c := range res.Checks {
		send(c.Name, boolValue(c.Passed), observability.ScoreBoolean, c.Comment)
	}
	if j := res.Judge; j != nil && j.Error == "" {
		send(ScoreJudge, j.Score, observability.ScoreNumeric, j.Verdict+": "+j.Reason)
	}
	send(ScoreLatency, float64(int(res.Latency*10))/10, observability.ScoreNumeric, "")
	send(agent.ScoreGuardRetry, boolValue(len(res.Outcome.Corrections) > 0), observability.ScoreBoolean,
		strings.Join(res.Outcome.Corrections, ", "))
}

func (res ItemResult) line() string {
	if res.Error != "" {
		return fmt.Sprintf("%-28s ОШИБКА: %s", res.ID, res.Error)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-28s", strings.TrimPrefix(res.ID, "sd-eval-"))
	for _, c := range res.Checks {
		if c.Name == ScoreChecksOK {
			continue
		}
		mark := "✓"
		if !c.Passed {
			mark = "✗"
		}
		fmt.Fprintf(&b, " %s%s", mark, strings.TrimSuffix(c.Name, "_ok"))
	}
	if j := res.Judge; j != nil {
		if j.Error != "" {
			b.WriteString(" судья: ошибка")
		} else {
			fmt.Fprintf(&b, " судья=%s", j.Verdict)
		}
	}
	if len(res.Outcome.Corrections) > 0 {
		fmt.Fprintf(&b, " ↻%s", strings.Join(res.Outcome.Corrections, ","))
	}
	fmt.Fprintf(&b, " %.1fс", res.Latency)
	return b.String()
}

func (r *Runner) logf(format string, args ...any) {
	if r.Log != nil {
		fmt.Fprintf(r.Log, format, args...)
	}
}

func boolValue(b bool) int {
	if b {
		return 1
	}
	return 0
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
