// Package tickets — заявки в службу поддержки: хранение в PostgreSQL и инструменты агента.
package tickets

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Допустимые значения (совпадают с CHECK в миграции 0002).
var (
	Categories = []string{"access", "password", "vpn", "email", "hardware", "software", "printing", "other"}
	Priorities = []string{"critical", "high", "medium", "low"}
)

// Assignee — линия поддержки.
const (
	LineFirst  = "L1"
	LineSecond = "L2"
)

// ErrNotFound — заявки нет или она принадлежит другому пользователю.
// Эти случаи намеренно не различаются, чтобы не раскрывать чужие номера.
var ErrNotFound = errors.New("ticket not found")

// Ticket — заявка.
type Ticket struct {
	Number           int64
	UserID           string
	SessionID        string
	Title            string
	Description      string
	Category         string
	Priority         string
	Status           string
	Assignee         string
	Escalated        bool
	EscalationReason string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	ResolvedAt       *time.Time
	Events           []Event // последние события, от старых к новым
}

// Key — номер в формате TCK-1001.
func (t Ticket) Key() string { return FormatKey(t.Number) }

// Event — запись в истории заявки.
type Event struct {
	Kind      string
	Author    string
	Message   string
	CreatedAt time.Time
}

// NewTicket — данные для создания заявки.
type NewTicket struct {
	UserID      string
	SessionID   string
	Title       string
	Description string
	Category    string
	Priority    string
	// Escalate сразу передает заявку второй линии.
	Escalate         bool
	EscalationReason string
}

// Repo — хранилище заявок.
type Repo struct {
	pool *pgxpool.Pool
}

func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

// Create создает заявку и событие "created" (и "escalated", если нужно).
func (r *Repo) Create(ctx context.Context, n NewTicket) (Ticket, error) {
	if err := n.validate(); err != nil {
		return Ticket{}, err
	}
	assignee := LineFirst
	if n.Escalate {
		assignee = LineSecond
	}

	var t Ticket
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO tickets (user_id, session_id, title, description, category, priority,
			                     assignee, escalated, escalation_reason)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING `+ticketColumns,
			n.UserID, n.SessionID, n.Title, n.Description, n.Category, n.Priority,
			assignee, n.Escalate, n.EscalationReason,
		).Scan(t.scanTargets()...)
		if err != nil {
			return err
		}
		if err := addEvent(ctx, tx, t.Number, "created", "agent", "Заявка создана ассистентом поддержки"); err != nil {
			return err
		}
		if n.Escalate {
			return addEvent(ctx, tx, t.Number, "escalated", "agent", "Передано второй линии: "+n.EscalationReason)
		}
		return nil
	})
	if err != nil {
		return Ticket{}, fmt.Errorf("create ticket: %w", err)
	}
	return t, nil
}

// Get возвращает заявку пользователя с последними событиями.
func (r *Repo) Get(ctx context.Context, userID string, number int64, lastEvents int) (Ticket, error) {
	var t Ticket
	err := r.pool.QueryRow(ctx,
		"SELECT "+ticketColumns+" FROM tickets WHERE number = $1 AND user_id = $2",
		number, userID,
	).Scan(t.scanTargets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("get ticket: %w", err)
	}

	rows, err := r.pool.Query(ctx, `
		SELECT kind, author, message, created_at FROM (
			SELECT kind, author, message, created_at, id FROM ticket_events
			WHERE ticket_number = $1 ORDER BY created_at DESC, id DESC LIMIT $2
		) e ORDER BY created_at, id`, number, lastEvents)
	if err != nil {
		return Ticket{}, fmt.Errorf("get ticket events: %w", err)
	}
	t.Events, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
	if err != nil {
		return Ticket{}, fmt.Errorf("get ticket events: %w", err)
	}
	return t, nil
}

// ListByUser возвращает заявки пользователя, новые первыми.
func (r *Repo) ListByUser(ctx context.Context, userID string, limit int) ([]Ticket, error) {
	rows, err := r.pool.Query(ctx,
		"SELECT "+ticketColumns+" FROM tickets WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2",
		userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	defer rows.Close()

	var list []Ticket
	for rows.Next() {
		var t Ticket
		if err := rows.Scan(t.scanTargets()...); err != nil {
			return nil, fmt.Errorf("scan ticket: %w", err)
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// FindOpenInSession возвращает последнюю незакрытую заявку пользователя, созданную
// в этом диалоге. Пустая category — любая категория. ErrNotFound, если такой нет.
// Нужна, чтобы агент не создавал дубли, когда пользователь дополняет обращение.
func (r *Repo) FindOpenInSession(ctx context.Context, userID, sessionID, category string) (Ticket, error) {
	var t Ticket
	err := r.pool.QueryRow(ctx, `
		SELECT `+ticketColumns+` FROM tickets
		WHERE user_id = $1 AND session_id = $2 AND session_id <> ''
		  AND ($3 = '' OR category = $3)
		  AND status IN ('new', 'in_progress', 'waiting_for_user')
		ORDER BY created_at DESC LIMIT 1`,
		userID, sessionID, category,
	).Scan(t.scanTargets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("find open ticket: %w", err)
	}
	return t, nil
}

// AddComment добавляет комментарий к заявке пользователя.
func (r *Repo) AddComment(ctx context.Context, userID string, number int64, author, message string) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			"UPDATE tickets SET updated_at = now() WHERE number = $1 AND user_id = $2", number, userID)
		if err != nil {
			return fmt.Errorf("add comment: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return addEvent(ctx, tx, number, "comment", author, message)
	})
}

// Escalate передает заявку пользователя второй линии.
func (r *Repo) Escalate(ctx context.Context, userID string, number int64, reason string) (Ticket, error) {
	var t Ticket
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			UPDATE tickets SET escalated = true, escalation_reason = $3, assignee = $4,
			       status = CASE WHEN status IN ('resolved', 'closed') THEN 'new' ELSE status END,
			       resolved_at = NULL, updated_at = now()
			WHERE number = $1 AND user_id = $2
			RETURNING `+ticketColumns,
			number, userID, reason, LineSecond,
		).Scan(t.scanTargets()...)
		if err != nil {
			return err
		}
		return addEvent(ctx, tx, number, "escalated", "agent", "Передано второй линии: "+reason)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Ticket{}, ErrNotFound
	}
	if err != nil {
		return Ticket{}, fmt.Errorf("escalate ticket: %w", err)
	}
	return t, nil
}

const ticketColumns = `number, user_id, session_id, title, description, category, priority, status,
	assignee, escalated, escalation_reason, created_at, updated_at, resolved_at`

func (t *Ticket) scanTargets() []any {
	return []any{&t.Number, &t.UserID, &t.SessionID, &t.Title, &t.Description, &t.Category, &t.Priority,
		&t.Status, &t.Assignee, &t.Escalated, &t.EscalationReason, &t.CreatedAt, &t.UpdatedAt, &t.ResolvedAt}
}

func addEvent(ctx context.Context, tx pgx.Tx, number int64, kind, author, message string) error {
	_, err := tx.Exec(ctx,
		"INSERT INTO ticket_events (ticket_number, kind, author, message) VALUES ($1, $2, $3, $4)",
		number, kind, author, message)
	return err
}

func (n NewTicket) validate() error {
	switch {
	case strings.TrimSpace(n.UserID) == "":
		return errors.New("user is required")
	case strings.TrimSpace(n.Title) == "":
		return errors.New("title is required")
	case strings.TrimSpace(n.Description) == "":
		return errors.New("description is required")
	case !slices.Contains(Categories, n.Category):
		return fmt.Errorf("unknown category %q", n.Category)
	case !slices.Contains(Priorities, n.Priority):
		return fmt.Errorf("unknown priority %q", n.Priority)
	}
	return nil
}

// FormatKey превращает номер в TCK-1001.
func FormatKey(number int64) string { return "TCK-" + strconv.FormatInt(number, 10) }

var keyRe = regexp.MustCompile(`(?i)^\s*(?:tck\s*[-_ ]?\s*)?#?(\d{1,18})\s*$`)

// ParseKey понимает "TCK-1001", "tck 1001", "#1001" и "1001".
func ParseKey(s string) (int64, error) {
	m := keyRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid ticket number %q, expected TCK-<number>", s)
	}
	return strconv.ParseInt(m[1], 10, 64)
}
