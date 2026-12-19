// Package agent — агент поддержки: классификация обращения, ReAct-агент Eino ADK
// с инструментами и память в рамках сессии.
package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/memory"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
	"service-desk-agent/internal/session"
)

// Tracer — корневое наблюдение запроса в Langfuse (реализует observability.Tracer).
type Tracer interface {
	StartTrace(ctx context.Context, opts ...langfuse.TraceOption) context.Context
	EndTrace(ctx context.Context, output string)
}

// Config — зависимости агента.
type Config struct {
	Model  model.ToolCallingChatModel
	Tools  []tool.BaseTool
	Memory memory.Store
	// Prompts — источник промптов (Langfuse с кэшем); nil — тексты из кода.
	Prompts PromptSource
	Tracer  Tracer // nil — без трейсинга
	// MaxIterations — сколько раз модель может вызвать инструменты за один ответ.
	MaxIterations int
	// Release — версия приложения, попадает в трейс.
	Release string
	// Now — текущее время (для тестов).
	Now func() time.Time
}

// PromptSource отдает промпт по имени (реализует prompts.Store).
type PromptSource interface {
	Get(ctx context.Context, name string) prompts.Prompt
}

// Agent обрабатывает сообщения пользователей.
type Agent struct {
	cfg        Config
	runner     *adk.Runner
	classifier *classifier
}

// Reply — ответ агента на одно сообщение.
type Reply struct {
	Text    string
	TraceID string
	// ObservationID — корневое наблюдение трейса: к нему прогон оценки привязывает scores.
	ObservationID  string
	Classification Classification
	ToolCalls      []ToolCall
	// Prompts — версии промптов, по которым построен ответ (версия 0 — текст из кода).
	Prompts []observability.PromptRef
	// Corrections — правила проверки ответа, которые нарушил первый вариант (см. guard.go);
	// после них модель отвечала повторно.
	Corrections []string
}

// ToolCall — вызов инструмента за время ответа.
type ToolCall struct {
	Name      string
	Arguments string
	Result    string
}

// fallbackReply — ответ, если модель не уложилась в лимит шагов.
const fallbackReply = "Не получилось разобраться с вопросом автоматически. Могу передать обращение специалисту — написать ему?"

func New(ctx context.Context, cfg Config) (*Agent, error) {
	if cfg.MaxIterations == 0 {
		cfg.MaxIterations = 6
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Memory == nil {
		cfg.Memory = memory.NewInMemory(20, 2*time.Hour)
	}
	if cfg.Prompts == nil {
		cfg.Prompts = prompts.Static(DefaultPrompts())
	}

	chatAgent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:        "support_agent",
		Description: "Ассистент первой линии ИТ-поддержки",
		Model:       cfg.Model,
		ToolsConfig: adk.ToolsConfig{
			ToolsNodeConfig: compose.ToolsNodeConfig{Tools: cfg.Tools},
		},
		// Системный промпт добавляется в сообщения в Handle: встроенная подстановка
		// Instruction через f-string ломается на фигурных скобках в тексте.
		MaxIterations: cfg.MaxIterations,
	})
	if err != nil {
		return nil, fmt.Errorf("create chat model agent: %w", err)
	}

	cls, err := newClassifier(ctx, cfg.Model)
	if err != nil {
		return nil, err
	}

	return &Agent{
		cfg:        cfg,
		runner:     adk.NewRunner(ctx, adk.RunnerConfig{Agent: chatAgent}),
		classifier: cls,
	}, nil
}

// Handle отвечает на сообщение пользователя в рамках сессии.
func (a *Agent) Handle(ctx context.Context, s session.Info, text string) (reply *Reply, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("empty message")
	}
	if s.UserID == "" || s.SessionID == "" {
		return nil, errors.New("user and session are required")
	}

	reply = &Reply{TraceID: observability.NewTraceID()}
	ctx = session.With(ctx, s)
	if a.cfg.Tracer != nil {
		opts := []langfuse.TraceOption{
			langfuse.WithID(reply.TraceID),
			langfuse.WithName("support-chat"),
			langfuse.WithSessionID(s.SessionID),
			langfuse.WithUserID(s.UserID),
			langfuse.WithRelease(a.cfg.Release),
			langfuse.WithInput(text),
			langfuse.WithObservationType(langfuse.ObservationTypeAgent),
		}
		// В прогоне оценки трейс получает environment experiment и атрибуты элемента датасета.
		opts = append(opts, observability.ExperimentTraceOptions(ctx)...)
		ctx = observability.MarkExperimentRoot(a.cfg.Tracer.StartTrace(ctx, opts...))
		reply.ObservationID = observability.RootObservationID(ctx)
		defer func() {
			out := ""
			if reply != nil {
				out = reply.Text
			}
			if err != nil {
				out = "error: " + err.Error()
			}
			a.cfg.Tracer.EndTrace(ctx, out)
		}()
	}

	history := a.cfg.Memory.Load(s.SessionID)

	clsPrompt := a.cfg.Prompts.Get(ctx, PromptClassifier)
	sysPrompt := a.cfg.Prompts.Get(ctx, PromptSystem)
	reply.Prompts = []observability.PromptRef{sysPrompt.Ref(), clsPrompt.Ref()}

	// Классификация помогает агенту, но не обязательна: при сбое продолжаем без нее.
	// WithPrompt связывает генерацию с версией промпта в Langfuse.
	reply.Classification, err = a.classifier.classify(
		observability.WithPrompt(ctx, clsPrompt.Ref()), clsPrompt.Text, history, text)
	if err != nil {
		log.Printf("classify: %v", err)
		reply.Classification = Classification{Error: err.Error()}
	}

	msgs := make([]*schema.Message, 0, len(history)+2)
	msgs = append(msgs, schema.SystemMessage(a.systemPrompt(sysPrompt, reply.Classification)))
	msgs = append(msgs, history...)
	msgs = append(msgs, schema.UserMessage(text))

	agentCtx := observability.WithPrompt(ctx, sysPrompt.Ref())
	final, calls, transcript, err := a.run(agentCtx, msgs)
	if err == nil && final != fallbackReply {
		final, calls, err = a.correct(agentCtx, reply, msgs, transcript, final, calls, text, historyText(history, text))
	}
	reply.ToolCalls = calls
	if err != nil {
		return nil, err
	}
	reply.Text = final

	a.cfg.Memory.Append(s.SessionID, schema.UserMessage(text), schema.AssistantMessage(final, nil))
	return reply, nil
}

// correct проверяет ответ правилами из guard.go. При нарушении модель получает замечание вместе
// со всем ходом первой попытки (вызовы инструментов и их результаты) и отвечает еще раз — один раз.
// Ответ повторной попытки не перепроверяется: если он тоже нарушает правила, это видно в логе и в оценке.
func (a *Agent) correct(ctx context.Context, reply *Reply, msgs, transcript []*schema.Message,
	final string, calls []ToolCall, userText, known string) (string, []ToolCall, error) {
	issues := checkReply(reply.Classification, calls, final, userText, known)
	if len(issues) == 0 {
		return final, calls, nil
	}
	for _, c := range issues {
		reply.Corrections = append(reply.Corrections, c.Rule)
	}
	log.Printf("agent: ответ нарушает правила %v, повторная попытка", reply.Corrections)

	retry := slices.Concat(msgs, transcript, []*schema.Message{correctionMessage(issues)})
	final2, calls2, _, err := a.run(ctx, retry)
	calls = append(calls, calls2...)
	if err != nil {
		return "", calls, err
	}
	if final2 == fallbackReply {
		return final, calls, nil
	}
	if rest := checkReply(reply.Classification, calls, final2, userText, known); len(rest) > 0 {
		log.Printf("agent: после повторной попытки остались нарушения: %v", rest[0].Rule)
	}
	return final2, calls, nil
}

// run запускает ReAct-цикл и собирает финальный ответ, вызовы инструментов
// и все сообщения хода (для повторной попытки).
func (a *Agent) run(ctx context.Context, msgs []*schema.Message) (string, []ToolCall, []*schema.Message, error) {
	iter := a.runner.Run(ctx, msgs)

	var (
		final      string
		calls      []ToolCall
		transcript []*schema.Message
	)
	for {
		event, ok := iter.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			if errors.Is(event.Err, adk.ErrExceedMaxIterations) {
				log.Printf("agent: %v", event.Err)
				return fallbackReply, calls, transcript, nil
			}
			return "", calls, transcript, fmt.Errorf("agent: %w", event.Err)
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		msg, err := event.Output.MessageOutput.GetMessage()
		if err != nil {
			return "", calls, transcript, fmt.Errorf("agent message: %w", err)
		}
		transcript = append(transcript, msg)
		switch msg.Role {
		case schema.Assistant:
			for _, tc := range msg.ToolCalls {
				calls = append(calls, ToolCall{Name: tc.Function.Name, Arguments: tc.Function.Arguments})
			}
			if len(msg.ToolCalls) == 0 {
				final = strings.TrimSpace(msg.Content)
			}
		case schema.Tool:
			// Результат относится к последнему вызову без результата с тем же именем.
			for i := len(calls) - 1; i >= 0; i-- {
				if calls[i].Name == event.Output.MessageOutput.ToolName && calls[i].Result == "" {
					calls[i].Result = msg.Content
					break
				}
			}
		}
	}
	if final == "" {
		return fallbackReply, calls, transcript, nil
	}
	return final, calls, transcript, nil
}

func (a *Agent) systemPrompt(p prompts.Prompt, c Classification) string {
	now := a.cfg.Now().In(moscow)
	return p.Compile(map[string]string{
		"now":            fmt.Sprintf("%s, %s МСК", weekdayRU[now.Weekday()], now.Format("02.01.2006 15:04")),
		"classification": c.describe(),
	})
}

var weekdayRU = [...]string{"воскресенье", "понедельник", "вторник", "среда", "четверг", "пятница", "суббота"}

var moscow = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return time.FixedZone("MSK", 3*60*60)
	}
	return loc
}()
