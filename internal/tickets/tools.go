package tickets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"service-desk-agent/internal/session"
)

// Имена инструментов.
const (
	ToolGetStatus = "get_ticket_status"
	ToolCreate    = "create_ticket"
	ToolEscalate  = "escalate_to_human"
	ToolComment   = "add_ticket_comment"
)

// sla — сроки из статьи kb/support-sla.md. При изменении статьи обновить и здесь.
var sla = map[string]struct{ reaction, resolution string }{
	"critical": {"15 минут", "4 часа"},
	"high":     {"1 час", "1 рабочий день"},
	"medium":   {"4 часа", "3 рабочих дня"},
	"low":      {"1 рабочий день", "5 рабочих дней"},
}

var (
	statusRU = map[string]string{
		"new": "новая", "in_progress": "в работе", "waiting_for_user": "ждет ответа пользователя",
		"resolved": "решена", "closed": "закрыта",
	}
	priorityRU = map[string]string{"critical": "критический", "high": "высокий", "medium": "средний", "low": "низкий"}
	assigneeRU = map[string]string{LineFirst: "первая линия", LineSecond: "специалисты второй линии"}
)

// Аргументы инструментов. Пользователя здесь нет намеренно: он берется из session.

type GetStatusInput struct {
	TicketID string `json:"ticket_id" jsonschema_description:"Номер заявки в формате TCK-1001"`
}

type CreateInput struct {
	Title       string `json:"title" jsonschema_description:"Короткая суть проблемы, до 80 символов"`
	Description string `json:"description" jsonschema_description:"Подробности: что случилось, что пользователь уже пробовал, текст ошибки"`
	Category    string `json:"category" jsonschema:"enum=access,enum=password,enum=vpn,enum=email,enum=hardware,enum=software,enum=printing,enum=other" jsonschema_description:"Категория проблемы"`
	Priority    string `json:"priority" jsonschema:"enum=critical,enum=high,enum=medium,enum=low" jsonschema_description:"Приоритет по правилам службы поддержки: critical — только массовый сбой (не работает у многих), утечка данных, ввод пароля на фишинговом сайте, потеря или кража устройства; high — один сотрудник не может работать (например, сломан его ноутбук, нет доступа); medium — работать можно, но неудобно; low — консультации и плановые запросы. Раздражение пользователя не повышает приоритет"`
}

type CommentInput struct {
	TicketID string `json:"ticket_id" jsonschema_description:"Номер заявки в формате TCK-1001"`
	Comment  string `json:"comment" jsonschema_description:"Что добавить: новые подробности от пользователя"`
}

type EscalateInput struct {
	TicketID string `json:"ticket_id,omitempty" jsonschema_description:"Номер существующей заявки, если она есть. Если нет — будет создана новая"`
	Summary  string `json:"summary" jsonschema_description:"Краткое изложение проблемы и того, что уже сделано, чтобы специалист не переспрашивал"`
	Reason   string `json:"reason" jsonschema:"enum=user_request,enum=complex_issue,enum=angry_user,enum=security_incident" jsonschema_description:"Причина передачи: user_request — пользователь просит человека; complex_issue — вопрос вне базы знаний или требует действий специалиста; angry_user — пользователь раздражен или недоволен; security_incident — инцидент безопасности"`
	Priority string `json:"priority,omitempty" jsonschema:"enum=critical,enum=high,enum=medium,enum=low" jsonschema_description:"Приоритет новой заявки по тем же правилам, что в create_ticket (critical — только массовый сбой, утечка, фишинг, потеря устройства; раздражение пользователя не повышает приоритет). По умолчанию high"`
	Category string `json:"category,omitempty" jsonschema:"enum=access,enum=password,enum=vpn,enum=email,enum=hardware,enum=software,enum=printing,enum=other" jsonschema_description:"Категория новой заявки, по умолчанию other"`
}

var reasonRU = map[string]string{
	"user_request":      "пользователь попросил специалиста",
	"complex_issue":     "вопрос требует специалиста",
	"angry_user":        "пользователь недоволен",
	"security_incident": "инцидент безопасности",
}

// NewTools создает инструменты для работы с заявками.
func NewTools(repo *Repo) ([]tool.BaseTool, error) {
	getStatus, err := utils.InferTool(ToolGetStatus,
		"Показывает статус заявки пользователя по номеру: статус, приоритет, кто занимается и последние события. "+
			"Работает только с заявками текущего пользователя.",
		func(ctx context.Context, in GetStatusInput) (string, error) {
			s, err := session.From(ctx)
			if err != nil {
				return "", err
			}
			number, err := ParseKey(in.TicketID)
			if err != nil {
				return "Неверный номер заявки. Попроси пользователя назвать номер в формате TCK-1001.", nil
			}
			t, err := repo.Get(ctx, s.UserID, number, 3)
			if errors.Is(err, ErrNotFound) {
				return fmt.Sprintf("Заявка %s не найдена среди заявок пользователя.", FormatKey(number)), nil
			}
			if err != nil {
				return "", err
			}
			return describe(t), nil
		})
	if err != nil {
		return nil, err
	}

	create, err := utils.InferTool(ToolCreate,
		"Создает заявку в службу поддержки от имени текущего пользователя. Используй, когда в базе знаний нет "+
			"решения, решение не помогло или нужны действия сотрудников поддержки (выдача доступа, оборудования, "+
			"установка ПО не из каталога). Перед созданием убедись, что знаешь суть проблемы.",
		func(ctx context.Context, in CreateInput) (string, error) {
			s, err := session.From(ctx)
			if err != nil {
				return "", err
			}
			// Пользователь дополняет обращение в том же диалоге — не плодим дубли.
			if existing, err := repo.FindOpenInSession(ctx, s.UserID, s.SessionID, in.Category); err == nil {
				note := "Дополнение: " + strings.TrimSpace(in.Title+". "+in.Description)
				if err := repo.AddComment(ctx, s.UserID, existing.Number, "agent", note); err != nil {
					return "", err
				}
				return fmt.Sprintf("Новую заявку не создаю: в этом диалоге уже есть заявка %s «%s» по этой теме. "+
					"Новые подробности добавлены в нее комментарием. Сообщи пользователю номер %s.",
					existing.Key(), existing.Title, existing.Key()), nil
			} else if !errors.Is(err, ErrNotFound) {
				return "", err
			}
			t, err := repo.Create(ctx, NewTicket{
				UserID: s.UserID, SessionID: s.SessionID,
				Title: strings.TrimSpace(in.Title), Description: strings.TrimSpace(in.Description),
				Category: in.Category, Priority: in.Priority,
			})
			if err != nil {
				return "Не удалось создать заявку: " + err.Error() + ". Исправь аргументы и попробуй снова.", nil
			}
			s2 := sla[t.Priority]
			return fmt.Sprintf("Создана заявка %s «%s», приоритет %s. Время реакции — %s, решения — %s. "+
				"Статус можно узнать по номеру.", t.Key(), t.Title, priorityRU[t.Priority], s2.reaction, s2.resolution), nil
		})
	if err != nil {
		return nil, err
	}

	comment, err := utils.InferTool(ToolComment,
		"Добавляет в существующую заявку пользователя новые подробности (комментарий). Используй, когда "+
			"пользователь дополняет уже созданную заявку, вместо создания новой.",
		func(ctx context.Context, in CommentInput) (string, error) {
			s, err := session.From(ctx)
			if err != nil {
				return "", err
			}
			number, err := ParseKey(in.TicketID)
			if err != nil {
				return "Неверный номер заявки. Нужен номер в формате TCK-1001.", nil
			}
			text := strings.TrimSpace(in.Comment)
			if text == "" {
				return "Пустой комментарий: передай текст в поле comment.", nil
			}
			err = repo.AddComment(ctx, s.UserID, number, "agent", text)
			if errors.Is(err, ErrNotFound) {
				return fmt.Sprintf("Заявка %s не найдена среди заявок пользователя.", FormatKey(number)), nil
			}
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Комментарий добавлен в заявку %s.", FormatKey(number)), nil
		})
	if err != nil {
		return nil, err
	}

	escalate, err := utils.InferTool(ToolEscalate,
		"Передает обращение живому специалисту второй линии. Используй, если пользователь просит человека, "+
			"раздражен, проблема сложная или это инцидент безопасности. Если номера заявки нет, создает новую.",
		func(ctx context.Context, in EscalateInput) (string, error) {
			s, err := session.From(ctx)
			if err != nil {
				return "", err
			}
			if _, ok := reasonRU[in.Reason]; !ok {
				return "Неизвестная причина эскалации. Допустимо: user_request, complex_issue, angry_user, security_incident.", nil
			}
			reason := reasonRU[in.Reason]
			if summary := strings.TrimSpace(in.Summary); summary != "" {
				reason += ". " + summary
			}

			var t Ticket
			if strings.TrimSpace(in.TicketID) == "" {
				// Если в этом диалоге уже есть открытая заявка — эскалируем ее, а не создаем новую.
				// Инцидент безопасности переиспользует только уже критическую заявку (тот же инцидент),
				// а не, например, заявку о принтере из того же диалога.
				category := in.Category
				if in.Reason == "security_incident" {
					category = ""
				}
				existing, err := repo.FindOpenInSession(ctx, s.UserID, s.SessionID, category)
				switch {
				case err == nil && (in.Reason != "security_incident" || existing.Priority == "critical"):
					in.TicketID = existing.Key()
				case err != nil && !errors.Is(err, ErrNotFound):
					return "", err
				}
			}
			if strings.TrimSpace(in.TicketID) != "" {
				number, err := ParseKey(in.TicketID)
				if err != nil {
					return "Неверный номер заявки. Передай номер в формате TCK-1001 или оставь поле пустым.", nil
				}
				t, err = repo.Escalate(ctx, s.UserID, number, reason)
				if errors.Is(err, ErrNotFound) {
					return fmt.Sprintf("Заявка %s не найдена среди заявок пользователя.", FormatKey(number)), nil
				}
				if err != nil {
					return "", err
				}
			} else {
				priority := defaultString(in.Priority, "high")
				switch in.Reason {
				case "security_incident":
					priority = "critical"
				case "angry_user":
					// Правило службы поддержки: раздражение пользователя не повышает приоритет.
					// Модель регулярно ставит critical поломке у одного сотрудника.
					if priority == "critical" {
						priority = "high"
					}
				}
				t, err = repo.Create(ctx, NewTicket{
					UserID: s.UserID, SessionID: s.SessionID,
					Title:       truncate(firstLine(defaultString(in.Summary, "Обращение передано специалисту")), 80),
					Description: defaultString(in.Summary, "Пользователь попросил специалиста"),
					Category:    defaultString(in.Category, "other"),
					Priority:    priority,
					Escalate:    true, EscalationReason: reason,
				})
				if err != nil {
					return "Не удалось создать заявку: " + err.Error() + ". Исправь аргументы и попробуй снова.", nil
				}
			}
			return fmt.Sprintf("Обращение передано специалистам второй линии, заявка %s, приоритет %s. "+
				"Специалист свяжется с пользователем в течение %s (в рабочее время: будни 8:00–20:00 МСК; "+
				"критические инциденты — круглосуточно по телефону 5555).",
				t.Key(), priorityRU[t.Priority], sla[t.Priority].reaction), nil
		})
	if err != nil {
		return nil, err
	}

	return []tool.BaseTool{getStatus, create, comment, escalate}, nil
}

// describe — текст о заявке для модели.
func describe(t Ticket) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Заявка %s «%s»\n", t.Key(), t.Title)
	fmt.Fprintf(&b, "Статус: %s. Приоритет: %s. Занимается: %s.\n",
		statusRU[t.Status], priorityRU[t.Priority], assigneeRU[t.Assignee])
	fmt.Fprintf(&b, "Создана: %s. Обновлена: %s.\n", formatTime(t.CreatedAt), formatTime(t.UpdatedAt))
	if t.ResolvedAt != nil {
		fmt.Fprintf(&b, "Решена: %s. Если проблема осталась, заявку можно переоткрыть в течение 7 дней.\n",
			formatTime(*t.ResolvedAt))
	}
	if len(t.Events) > 0 {
		b.WriteString("Последние события:\n")
		for _, e := range t.Events {
			fmt.Fprintf(&b, "- %s, %s: %s\n", formatTime(e.CreatedAt), e.Author, e.Message)
		}
	}
	return strings.TrimSpace(b.String())
}

var moscow = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return time.FixedZone("MSK", 3*60*60)
	}
	return loc
}()

func formatTime(t time.Time) string { return t.In(moscow).Format("02.01.2006 15:04") + " МСК" }

func defaultString(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return strings.TrimSpace(s)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
