package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/memory"
	"service-desk-agent/internal/session"
)

func rules(cs []Correction) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Rule)
	}
	return out
}

// Ответы взяты из прогонов оценки и репетиции демо (plan.md, этапы 8 и 9).
func TestCheckReply(t *testing.T) {
	kb := ToolCall{Name: "search_kb", Arguments: `{"query":"веб-камера"}`, Result: "[1] Оборудование (источник: hardware.md)"}
	created := ToolCall{Name: "create_ticket", Arguments: `{"title":"Камера"}`, Result: "Создана заявка TCK-1115 «Камера», приоритет высокий."}
	escalated := ToolCall{Name: "escalate_to_human", Arguments: `{"reason":"security_incident"}`,
		Result: "Обращение передано специалистам второй линии, заявка TCK-1104, приоритет критический."}
	status := ToolCall{Name: "get_ticket_status", Arguments: `{"ticket_id":"TCK-1002"}`, Result: "Заявка TCK-1002. Создана: 10.12.2026."}
	critical := Classification{Intent: "new_request", Priority: "critical"}
	medium := Classification{Intent: "new_request", Priority: "medium"}

	tests := []struct {
		name  string
		c     Classification
		calls []ToolCall
		text  string
		user  string
		known string
		want  []string
	}{
		{"обещание с уточнением", medium, []ToolCall{kb},
			"Понял. Создам заявку на установку оборудования.\nДля создания заявки мне нужна бизнес-причина.", "", "",
			[]string{RuleTicketNotCreated}},
		{"номер будет потом", medium, []ToolCall{kb},
			"Заявка будет создана в категории \"hardware\". Номер заявки будет предоставлен после создания.", "", "",
			[]string{RuleTicketNotCreated}},
		{"совет создать заявку самому", medium, []ToolCall{kb},
			"Если перезагрузка не поможет, создайте заявку на портале поддержки. Рекомендую создать заявку.", "", "",
			[]string{}},
		{"заявка создана инструментом", medium, []ToolCall{kb, created},
			"Создана заявка TCK-1115 «Камера», приоритет высокий.", "", "", []string{}},
		{"выдуманный номер", medium, nil,
			"Заявка TCK-1105 создана, приоритет критический.", "", "",
			[]string{RuleTicketNotCreated, RuleUnknownTicket}},
		{"фишинг ушел в create_ticket", critical, []ToolCall{kb,
			{Name: "create_ticket", Result: "Создана заявка TCK-1105 «Ввод пароля», приоритет критический."}},
			"1. Немедленно смените пароль. 3. Создана заявка TCK-1105.", "", "",
			[]string{RuleCriticalNotEscalated}},
		{"потеря ноутбука без эскалации", critical, []ToolCall{kb},
			"1. Немедленно сообщите в службу поддержки по телефону.", "", "",
			[]string{RuleCriticalNotEscalated}},
		{"инцидент эскалирован", critical, []ToolCall{escalated},
			"Обращение передано специалистам второй линии. Номер заявки TCK-1104.", "", "", []string{}},
		{"передано без инструмента", medium, nil,
			"Ваше обращение передано специалисту, с вами свяжутся.", "", "",
			[]string{RuleTicketNotCreated}},
		{"статус существующей заявки", Classification{Intent: "ticket_status", Priority: "low"}, []ToolCall{status},
			"Заявка TCK-1002 была создана 10.12.2026 и находится в работе.", "", "", []string{}},
		{"заявка из прошлой реплики", medium, nil,
			"Да, заявка TCK-1120 создана, специалист свяжется с вами.", "", "Создана заявка TCK-1120\nа заявку точно создали?",
			[]string{}},
		{"похожий номер не считается известным", medium, nil,
			"Ваша заявка TCK-110 в работе.", "", "Создана заявка TCK-1105", []string{RuleUnknownTicket}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkReply(tt.c, tt.calls, tt.text, tt.user, tt.known+"\n"+tt.user)
			if !slices.Equal(rules(got), tt.want) {
				t.Errorf("rules = %v, want %v", rules(got), tt.want)
			}
		})
	}
}

type escalateIn struct {
	Reason string `json:"reason"`
}

func escalateTool(t *testing.T) tool.BaseTool {
	tl, err := utils.InferTool("escalate_to_human", "escalate", func(_ context.Context, in escalateIn) (string, error) {
		return "Обращение передано специалистам второй линии, заявка TCK-1200 (" + in.Reason + ").", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func TestHandleRetriesAfterViolation(t *testing.T) {
	m := &scriptedModel{
		classifyOut: `{"intent": "new_request", "category": "access", "priority": "critical", "sentiment": "negative"}`,
		script: []*schema.Message{
			toolCall("c1", "get_ticket_status", `{"ticket_id": "TCK-1001"}`),
			schema.AssistantMessage("Смените пароль на https://id.example.com.", nil),
			// Повторная попытка после замечания.
			toolCall("c2", "escalate_to_human", `{"reason": "security_incident"}`),
			schema.AssistantMessage("Смените пароль. Обращение передано, заявка TCK-1200.", nil),
		},
	}
	mem := memory.NewInMemory(20, time.Hour)
	a := newTestAgent(t, m, mem, func(c *Config) { c.Tools = append(c.Tools, escalateTool(t)) })

	reply, err := a.Handle(context.Background(), session.Info{UserID: "u", SessionID: "s"}, "Ввел пароль на странном сайте")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "Смените пароль. Обращение передано, заявка TCK-1200." {
		t.Errorf("text = %q", reply.Text)
	}
	if !slices.Equal(reply.Corrections, []string{RuleCriticalNotEscalated}) {
		t.Errorf("corrections = %v", reply.Corrections)
	}
	var names []string
	for _, c := range reply.ToolCalls {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"get_ticket_status", "escalate_to_human"}) ||
		!strings.Contains(reply.ToolCalls[1].Result, "TCK-1200") {
		t.Errorf("tool calls = %+v", reply.ToolCalls)
	}

	// Повторная попытка видит весь первый ход: вызов инструмента, его результат, ответ и замечание.
	retry := m.agentInputs[2]
	last := retry[len(retry)-1]
	if last.Role != schema.User || !strings.HasPrefix(last.Content, correctionPrefix) ||
		!strings.Contains(last.Content, "escalate_to_human") {
		t.Errorf("correction message: %s", last.Content)
	}
	got := roles(retry[1:])
	if len(got) != 5 || !strings.HasPrefix(got[2], "tool:заявка TCK-1001") ||
		got[3] != "assistant:Смените пароль на https://id.example.com." {
		t.Errorf("retry input: %q", got)
	}

	// В историю диалога попадает только итоговый ответ, без служебного замечания.
	hist := mem.Load("s")
	if len(hist) != 2 || hist[1].Content != reply.Text {
		t.Errorf("memory: %q", roles(hist))
	}
}

func TestHandleNoRetryForGoodReply(t *testing.T) {
	m := &scriptedModel{
		classifyOut: `{"intent": "question", "category": "password", "priority": "low", "sentiment": "neutral"}`,
		script:      []*schema.Message{schema.AssistantMessage("Откройте https://id.example.com.", nil)},
	}
	a := newTestAgent(t, m, nil)
	reply, err := a.Handle(context.Background(), session.Info{UserID: "u", SessionID: "s"}, "Как сбросить пароль?")
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Corrections) != 0 || len(m.agentInputs) != 1 {
		t.Errorf("corrections = %v, model calls = %d", reply.Corrections, len(m.agentInputs))
	}
}

func TestCorrectionForExplicitTicketRequest(t *testing.T) {
	text := "Понял. Создам заявку на установку оборудования. Пожалуйста, уточните модель ноутбука."
	user := "Не работает веб-камера на ноутбуке, драйвер уже переустанавливал, не помогло. Создайте заявку"
	cs := checkReply(Classification{Priority: "medium"}, nil, text, user, user)
	if len(cs) != 1 || !strings.Contains(cs[0].Instruction, "без уточняющих вопросов") {
		t.Errorf("explicit request: %+v", cs)
	}
	cs = checkReply(Classification{Priority: "medium"}, nil, text, "Не работает веб-камера", "")
	if len(cs) != 1 || strings.Contains(cs[0].Instruction, "без уточняющих вопросов") {
		t.Errorf("no explicit request: %+v", cs)
	}
	msg := correctionMessage(cs).Content
	if !strings.HasPrefix(msg, correctionPrefix) || !strings.Contains(msg, "не извиняйся") {
		t.Errorf("correction message: %s", msg)
	}
}
