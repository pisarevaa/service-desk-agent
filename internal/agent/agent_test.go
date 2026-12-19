package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/memory"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/prompts"
	"service-desk-agent/internal/session"
)

// scriptedModel отвечает классификатору фиксированным JSON, а агенту — по сценарию.
type scriptedModel struct {
	mu          sync.Mutex
	classifyOut string
	// classifierText — по нему модель узнает вызов классификатора (по умолчанию ClassifierPrompt).
	classifierText string
	script         []*schema.Message
	agentInputs    [][]*schema.Message
}

func (m *scriptedModel) Generate(_ context.Context, in []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cls := m.classifierText
	if cls == "" {
		cls = ClassifierPrompt
	}
	if len(in) > 0 && in[0].Content == cls {
		return schema.AssistantMessage(m.classifyOut, nil), nil
	}
	m.agentInputs = append(m.agentInputs, in)
	if len(m.script) == 0 {
		return nil, errors.New("script exhausted")
	}
	out := m.script[0]
	m.script = m.script[1:]
	return out, nil
}

func (m *scriptedModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("not implemented")
}

func (m *scriptedModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func toolCall(id, name, args string) *schema.Message {
	return schema.AssistantMessage("", []schema.ToolCall{{ID: id, Function: schema.FunctionCall{Name: name, Arguments: args}}})
}

type statusIn struct {
	TicketID string `json:"ticket_id"`
}

// statusTool возвращает пользователя из session, чтобы проверить, что context доходит до инструментов.
func statusTool(t *testing.T) tool.BaseTool {
	tl, err := utils.InferTool("get_ticket_status", "status", func(ctx context.Context, in statusIn) (string, error) {
		s, err := session.From(ctx)
		if err != nil {
			return "", err
		}
		return "заявка " + in.TicketID + " пользователя " + s.UserID + ": в работе", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func newTestAgent(t *testing.T, m *scriptedModel, mem memory.Store, opts ...func(*Config)) *Agent {
	t.Helper()
	cfg := Config{
		Model:  m,
		Tools:  []tool.BaseTool{statusTool(t)},
		Memory: mem,
		Now:    func() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, moscow) },
	}
	for _, o := range opts {
		o(&cfg)
	}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestHandleWithToolAndMemory(t *testing.T) {
	m := &scriptedModel{
		classifyOut: "Думаю...\n```json\n{\"intent\": \"ticket_status\", \"category\": \"hardware\", \"priority\": \"low\", \"sentiment\": \"neutral\"}\n```",
		script: []*schema.Message{
			toolCall("c1", "get_ticket_status", `{"ticket_id": "TCK-1002"}`),
			schema.AssistantMessage("Заявка TCK-1002 в работе.", nil),
			schema.AssistantMessage("Пожалуйста!", nil),
		},
	}
	mem := memory.NewInMemory(20, time.Hour)
	a := newTestAgent(t, m, mem)
	s := session.Info{UserID: "demo-user", SessionID: "s-1"}

	reply, err := a.Handle(context.Background(), s, "Что с заявкой TCK-1002?")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "Заявка TCK-1002 в работе." {
		t.Errorf("text = %q", reply.Text)
	}
	if len(reply.TraceID) != 32 {
		t.Errorf("trace id = %q", reply.TraceID)
	}
	want := Classification{Intent: "ticket_status", Category: "hardware", Priority: "low", Sentiment: "neutral"}
	if reply.Classification != want {
		t.Errorf("classification = %+v", reply.Classification)
	}
	if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].Name != "get_ticket_status" ||
		!strings.Contains(reply.ToolCalls[0].Result, "пользователя demo-user") {
		t.Errorf("tool calls = %+v", reply.ToolCalls)
	}

	// Системный промпт содержит дату и результат классификации.
	sys := m.agentInputs[0][0]
	if sys.Role != schema.System || !strings.Contains(sys.Content, "понедельник, 21.12.2026 10:00") ||
		!strings.Contains(sys.Content, "намерение: ticket_status") {
		t.Errorf("system prompt:\n%s", sys.Content)
	}

	// Второе сообщение видит историю первого обмена.
	if _, err := a.Handle(context.Background(), s, "Спасибо"); err != nil {
		t.Fatal(err)
	}
	second := m.agentInputs[len(m.agentInputs)-1]
	if len(second) != 4 || second[1].Content != "Что с заявкой TCK-1002?" ||
		second[2].Content != "Заявка TCK-1002 в работе." || second[3].Content != "Спасибо" {
		t.Errorf("second turn input: %v", roles(second))
	}
	if got := mem.Load("s-1"); len(got) != 4 {
		t.Errorf("memory has %d messages, want 4", len(got))
	}
}

func TestHandleMaxIterations(t *testing.T) {
	var script []*schema.Message
	for range 10 {
		script = append(script, toolCall("c", "get_ticket_status", `{"ticket_id": "TCK-1"}`))
	}
	m := &scriptedModel{classifyOut: "не JSON", script: script}
	a := newTestAgent(t, m, nil)

	reply, err := a.Handle(context.Background(), session.Info{UserID: "u", SessionID: "s"}, "привет")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != fallbackReply {
		t.Errorf("text = %q", reply.Text)
	}
	if reply.Classification.Error == "" {
		t.Error("want classification error for non-JSON output")
	}
}

func TestHandleValidation(t *testing.T) {
	a := newTestAgent(t, &scriptedModel{}, nil)
	if _, err := a.Handle(context.Background(), session.Info{UserID: "u", SessionID: "s"}, "  "); err == nil {
		t.Error("want error for empty message")
	}
	if _, err := a.Handle(context.Background(), session.Info{SessionID: "s"}, "привет"); err == nil {
		t.Error("want error without user")
	}
}

func TestParseClassification(t *testing.T) {
	c := parseClassification(`{"intent": "HUMAN", "category": "coffee", "priority": "high", "sentiment": "angry"}`)
	if c.Intent != "human" || c.Category != "" || c.Priority != "high" || c.Sentiment != "angry" || c.Error != "" {
		t.Errorf("got %+v", c)
	}
	if !strings.Contains(c.describe(), "escalate_to_human") {
		t.Errorf("describe must hint escalation:\n%s", c.describe())
	}
	if parseClassification("{broken").Error == "" {
		t.Error("want error for broken JSON")
	}
}

func roles(msgs []*schema.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = string(m.Role) + ":" + m.Content
	}
	return out
}

type versionedPrompts map[string]prompts.Prompt

func (v versionedPrompts) Get(_ context.Context, name string) prompts.Prompt { return v[name] }

func TestHandleUsesPromptsFromSource(t *testing.T) {
	src := versionedPrompts{
		PromptSystem: {Name: PromptSystem, Version: 3, Text: "Версия 3. Сейчас {{now}}. {{classification}}"},
		PromptClassifier: {Name: PromptClassifier, Version: 5,
			Text: "Классификатор v5"},
	}
	m := &scriptedModel{
		classifierText: "Классификатор v5",
		classifyOut:    `{"intent": "smalltalk", "category": "other", "priority": "low", "sentiment": "positive"}`,
		script:         []*schema.Message{schema.AssistantMessage("Здравствуйте!", nil)},
	}
	a := newTestAgent(t, m, nil, func(c *Config) { c.Prompts = src })

	reply, err := a.Handle(context.Background(), session.Info{UserID: "u", SessionID: "s"}, "Привет")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Classification.Intent != "smalltalk" {
		t.Errorf("classifier did not get prompt from source: %+v", reply.Classification)
	}
	sys := m.agentInputs[0][0].Content
	if !strings.HasPrefix(sys, "Версия 3. Сейчас понедельник, 21.12.2026 10:00 МСК. ") ||
		!strings.Contains(sys, "намерение: smalltalk") {
		t.Errorf("system prompt:\n%s", sys)
	}
	want := []observability.PromptRef{{Name: PromptSystem, Version: 3}, {Name: PromptClassifier, Version: 5}}
	if !slices.Equal(reply.Prompts, want) {
		t.Errorf("reply prompts = %+v", reply.Prompts)
	}
}
