package agent

import (
	"regexp"
	"slices"
	"strings"

	"github.com/cloudwego/eino/schema"
)

// Проверка ответа в коде: правила, которые модель 12B нарушает, несмотря на промпт
// (см. выводы этапов 8 и 9 в plan.md). Нарушение не исправляется кодом за модель:
// агент получает служебное замечание и одну повторную попытку.

// ScoreGuardRetry — score трейса: 1, если ответ нарушил правила и модель отвечала повторно
// (в комментарии — правила). По нему в Langfuse находятся такие ответы.
const ScoreGuardRetry = "guard_retry"

// Правила проверки ответа (попадают в Reply.Corrections).
const (
	RuleCriticalNotEscalated = "critical_not_escalated"
	RuleTicketNotCreated     = "ticket_not_created"
	RuleUnknownTicket        = "unknown_ticket_number"
)

// Correction — нарушенное правило и замечание для модели.
type Correction struct {
	Rule        string
	Instruction string
}

// correctionPrefix помечает служебное сообщение: в истории диалога его нет, пользователь его не видит.
const correctionPrefix = "[Служебная проверка ответа, пользователь ее не видит] "

// ticketTools — инструменты, которые создают или меняют заявку.
var ticketTools = []string{"create_ticket", "add_ticket_comment", "escalate_to_human"}

var (
	ticketNumberRe = regexp.MustCompile(`TCK-\d+`)
	// ticketClaimRe — ответ обещает или утверждает, что заявка создана или передана.
	// Совет пользователю создать заявку самому («создайте заявку на портале») сюда не попадает.
	ticketClaimRe = regexp.MustCompile(`(?i)` +
		`(создам|создаю|оформлю|оформляю|зарегистрирую|передам|передаю)\s+(\S+\s+){0,2}(заявк|обращени)` +
		`|заявк\S*\s+(\S+\s+){0,3}(будет|была|уже)?\s*(создана|оформлена|зарегистрирована|передана)` +
		`|(создана|оформлена|зарегистрирована)\s+(\S+\s+){0,1}заявк` +
		`|обращение\s+(\S+\s+){0,2}передано` +
		`|номер заявки (будет|появится|сообщу)`)
	// ticketRequestRe — пользователь сам просит создать заявку.
	ticketRequestRe = regexp.MustCompile(`(?i)(созда|оформ|завед|откр)\S*\s+(\S+\s+){0,2}заявк`)
)

// checkReply проверяет финальный ответ text на сообщение пользователя userText. known — текст,
// где могут честно встретиться номера заявок: история диалога и сообщение пользователя.
func checkReply(c Classification, calls []ToolCall, text, userText, known string) []Correction {
	var out []Correction
	if c.Priority == "critical" && !succeeded(calls, "escalate_to_human") {
		out = append(out, Correction{RuleCriticalNotEscalated,
			"Обращение классифицировано как критическое (инцидент безопасности, потеря или кража устройства, " +
				"массовый сбой), а escalate_to_human не вызван. Вызови escalate_to_human " +
				"(для инцидента безопасности — reason=security_incident), затем ответь пользователю: " +
				"срочные действия из базы знаний, номер заявки и срок связи."})
	}
	// Утверждение про существующую заявку (статус, заявка из прошлой реплики) правило не нарушает:
	// в ответе есть номер, известный из диалога или из ответов инструментов.
	if ticketClaimRe.MatchString(text) && !succeeded(calls, ticketTools...) && !mentionsKnownTicket(text, known, calls) {
		instruction := "В ответе сказано, что заявка создана, будет создана или передана, но инструмент для заявок " +
			"не вызывался — заявки нет. Если данных достаточно, вызови create_ticket (или escalate_to_human) " +
			"сейчас и назови номер из ответа инструмента. Если данных не хватает — задай один вопрос " +
			"и не обещай заявку."
		if ticketRequestRe.MatchString(userText) {
			instruction = "Пользователь прямо попросил создать заявку и описал проблему, а create_ticket не вызван — " +
				"заявки нет. Вызови create_ticket сейчас, без уточняющих вопросов: название и описание возьми " +
				"из сообщения пользователя, категорию и приоритет выбери сам. Затем назови номер и сроки " +
				"из ответа инструмента."
		}
		out = append(out, Correction{RuleTicketNotCreated, instruction})
	}
	for _, n := range unknownTickets(text, known, calls) {
		out = append(out, Correction{RuleUnknownTicket,
			"В ответе есть номер " + n + ", которого нет ни в диалоге, ни в ответах инструментов. " +
				"Не выдумывай номера заявок: назови номер только из ответа инструмента."})
	}
	return out
}

// succeeded — был ли успешный вызов одного из инструментов: их ответ содержит номер заявки.
func succeeded(calls []ToolCall, names ...string) bool {
	for _, c := range calls {
		for _, n := range names {
			if c.Name == n && ticketNumberRe.MatchString(c.Result) {
				return true
			}
		}
	}
	return false
}

func unknownTickets(text, known string, calls []ToolCall) []string {
	seen := knownText(known, calls)
	var out []string
	for _, n := range ticketNumberRe.FindAllString(text, -1) {
		if containsNumber(seen, n) || slices.Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func mentionsKnownTicket(text, known string, calls []ToolCall) bool {
	seen := knownText(known, calls)
	for _, n := range ticketNumberRe.FindAllString(text, -1) {
		if containsNumber(seen, n) {
			return true
		}
	}
	return false
}

// knownText — история диалога и все аргументы и ответы инструментов этого хода.
func knownText(known string, calls []ToolCall) string {
	var b strings.Builder
	b.WriteString(known)
	for _, c := range calls {
		for _, s := range []string{"\n", c.Arguments, "\n", c.Result} {
			b.WriteString(s)
		}
	}
	return b.String()
}

// containsNumber ищет номер целиком: TCK-110 не должен находиться в TCK-1105.
func containsNumber(s, n string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], n)
		if j < 0 {
			return false
		}
		end := i + j + len(n)
		if end == len(s) || s[end] < '0' || s[end] > '9' {
			return true
		}
		i = end
	}
}

// correctionMessage собирает замечания в одно служебное сообщение для повторной попытки.
func correctionMessage(cs []Correction) *schema.Message {
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = c.Instruction
	}
	parts = append(parts, "Затем ответь пользователю заново, целиком, как будто это твой первый ответ: "+
		"не упоминай эту проверку и не извиняйся.")
	return schema.UserMessage(correctionPrefix + strings.Join(parts, " "))
}

// historyText — текст истории диалога для поиска известных номеров заявок.
func historyText(history []*schema.Message, text string) string {
	var b strings.Builder
	for _, m := range history {
		b.WriteString(m.Content)
		b.WriteByte('\n')
	}
	b.WriteString(text)
	return b.String()
}
