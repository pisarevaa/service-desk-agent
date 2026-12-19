package tickets

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"

	"service-desk-agent/internal/dbtest"
	"service-desk-agent/internal/session"
)

func TestParseKey(t *testing.T) {
	ok := map[string]int64{
		"TCK-1001": 1001, "tck-1001": 1001, "TCK 1001": 1001, "tck1001": 1001,
		"#1001": 1001, "1001": 1001, " TCK-42 ": 42, "TCK_7": 7,
	}
	for in, want := range ok {
		got, err := ParseKey(in)
		if err != nil || got != want {
			t.Errorf("ParseKey(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "TCK-", "ABC-1001", "1001; DROP TABLE tickets", "TCK-12a"} {
		if _, err := ParseKey(in); err == nil {
			t.Errorf("ParseKey(%q) succeeded, want error", in)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("Привет, мир", 7); got != "Привет…" {
		t.Errorf("truncate = %q", got)
	}
	if got := truncate("коротко", 80); got != "коротко" {
		t.Errorf("truncate = %q", got)
	}
}

func TestToolSchemas(t *testing.T) {
	tools, err := NewTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools {
		info, err := tl.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		schema, err := info.ParamsOneOf.ToJSONSchema()
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(schema)
		s := string(raw)
		if strings.Contains(s, "user") && !strings.Contains(s, "user_request") {
			t.Errorf("%s: schema must not accept a user id from the model: %s", info.Name, s)
		}
		if info.Name == ToolCreate && !strings.Contains(s, `"critical"`) {
			t.Errorf("%s: priority enum missing: %s", info.Name, s)
		}
	}
}

// Интеграционные тесты на временной базе: демо-данные из миграции 0003 уже на месте.
func TestRepoAndTools(t *testing.T) {
	pool := dbtest.NewPool(t)
	repo := NewRepo(pool)
	tools, err := NewTools(repo)
	if err != nil {
		t.Fatal(err)
	}
	run := toolRunner(t, tools)

	demo := session.With(context.Background(), session.Info{UserID: "demo-user", SessionID: "s-1"})
	other := session.With(context.Background(), session.Info{UserID: "other-user", SessionID: "s-2"})

	t.Run("status of own ticket", func(t *testing.T) {
		out := run(demo, ToolGetStatus, `{"ticket_id": "tck 1002"}`)
		for _, want := range []string{"TCK-1002", "в работе", "специалисты второй линии", "Монитор заказан"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
	})

	t.Run("other user's ticket is not disclosed", func(t *testing.T) {
		out := run(demo, ToolGetStatus, `{"ticket_id": "TCK-1004"}`)
		if !strings.Contains(out, "не найдена") || strings.Contains(out, "Финансы") {
			t.Errorf("leaked or wrong output:\n%s", out)
		}
		// А владелец видит.
		if out := run(other, ToolGetStatus, `{"ticket_id": "TCK-1004"}`); !strings.Contains(out, "Финансы") {
			t.Errorf("owner cannot see own ticket:\n%s", out)
		}
	})

	t.Run("invalid number", func(t *testing.T) {
		if out := run(demo, ToolGetStatus, `{"ticket_id": "мой тикет"}`); !strings.Contains(out, "Неверный номер") {
			t.Errorf("output:\n%s", out)
		}
	})

	var createdKey string
	t.Run("create ticket", func(t *testing.T) {
		out := run(demo, ToolCreate, `{"title": "Не печатает принтер на 3 этаже", "description": "Пропуск не распознается",
			"category": "printing", "priority": "medium"}`)
		if !strings.Contains(out, "TCK-1101") || !strings.Contains(out, "4 часа") {
			t.Fatalf("output:\n%s", out)
		}
		createdKey = "TCK-1101"
		tk, err := repo.Get(context.Background(), "demo-user", 1101, 10)
		if err != nil {
			t.Fatal(err)
		}
		if tk.SessionID != "s-1" || tk.Status != "new" || tk.Assignee != LineFirst || len(tk.Events) != 1 {
			t.Errorf("unexpected ticket: %+v", tk)
		}
	})

	t.Run("create rejects unknown category", func(t *testing.T) {
		out := run(demo, ToolCreate, `{"title": "x", "description": "y", "category": "coffee", "priority": "low"}`)
		if !strings.Contains(out, "Не удалось создать") {
			t.Errorf("output:\n%s", out)
		}
	})

	t.Run("escalate existing ticket", func(t *testing.T) {
		out := run(demo, ToolEscalate, `{"ticket_id": "`+createdKey+`", "summary": "Пользователь третий раз пишет", "reason": "angry_user"}`)
		if !strings.Contains(out, createdKey) || !strings.Contains(out, "второй линии") {
			t.Fatalf("output:\n%s", out)
		}
		tk, err := repo.Get(context.Background(), "demo-user", 1101, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !tk.Escalated || tk.Assignee != LineSecond || !strings.Contains(tk.EscalationReason, "недоволен") {
			t.Errorf("not escalated: %+v", tk)
		}
	})

	t.Run("escalating resolved ticket reopens it", func(t *testing.T) {
		run(demo, ToolEscalate, `{"ticket_id": "TCK-1001", "summary": "VPN снова не работает", "reason": "complex_issue"}`)
		tk, err := repo.Get(context.Background(), "demo-user", 1001, 10)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Status != "new" || tk.ResolvedAt != nil {
			t.Errorf("not reopened: status=%s resolved_at=%v", tk.Status, tk.ResolvedAt)
		}
	})

	t.Run("escalate without ticket creates one", func(t *testing.T) {
		out := run(demo, ToolEscalate, `{"summary": "Ввел пароль на фишинговом сайте", "reason": "security_incident"}`)
		if !strings.Contains(out, "TCK-1102") || !strings.Contains(out, "критический") || !strings.Contains(out, "15 минут") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("create in the same session does not duplicate", func(t *testing.T) {
		out := run(demo, ToolCreate, `{"title": "Принтер", "description": "Оказалось, не печатает весь этаж",
			"category": "printing", "priority": "high"}`)
		if !strings.Contains(out, "Новую заявку не создаю") || !strings.Contains(out, "TCK-1101") {
			t.Fatalf("output:\n%s", out)
		}
		tk, err := repo.Get(context.Background(), "demo-user", 1101, 10)
		if err != nil {
			t.Fatal(err)
		}
		last := tk.Events[len(tk.Events)-1]
		if last.Kind != "comment" || !strings.Contains(last.Message, "весь этаж") {
			t.Errorf("last event = %+v", last)
		}
		if list, _ := repo.ListByUser(context.Background(), "demo-user", 100); len(list) != 5 {
			t.Errorf("demo-user has %d tickets, want 5 (3 demo + 1101 + 1102)", len(list))
		}
	})

	t.Run("same category in another session creates a new ticket", func(t *testing.T) {
		otherSession := session.With(context.Background(), session.Info{UserID: "demo-user", SessionID: "s-3"})
		out := run(otherSession, ToolCreate, `{"title": "Принтер", "description": "Не печатает",
			"category": "printing", "priority": "medium"}`)
		if !strings.Contains(out, "Создана заявка TCK-1103") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("repeated security escalation reuses the critical ticket", func(t *testing.T) {
		out := run(demo, ToolEscalate, `{"summary": "Передайте специалисту", "reason": "security_incident"}`)
		if !strings.Contains(out, "TCK-1102") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("escalate without number picks open ticket of the session", func(t *testing.T) {
		// Самая свежая открытая заявка диалога s-1 — TCK-1102 (инцидент из предыдущего шага).
		out := run(demo, ToolEscalate, `{"summary": "Позовите человека", "reason": "user_request"}`)
		if !strings.Contains(out, "TCK-1102") || strings.Contains(out, "TCK-1104") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("add comment to own ticket only", func(t *testing.T) {
		out := run(demo, ToolComment, `{"ticket_id": "TCK-1002", "comment": "Нужен монитор 27 дюймов"}`)
		if !strings.Contains(out, "Комментарий добавлен в заявку TCK-1002") {
			t.Fatalf("output:\n%s", out)
		}
		tk, err := repo.Get(context.Background(), "demo-user", 1002, 1)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Events[0].Kind != "comment" || tk.Events[0].Message != "Нужен монитор 27 дюймов" {
			t.Errorf("last event = %+v", tk.Events[0])
		}
		if out := run(demo, ToolComment, `{"ticket_id": "TCK-1004", "comment": "x"}`); !strings.Contains(out, "не найдена") {
			t.Errorf("commented other user's ticket:\n%s", out)
		}
	})

	t.Run("angry user does not raise priority to critical", func(t *testing.T) {
		angry := session.With(context.Background(), session.Info{UserID: "demo-user", SessionID: "s-angry"})
		out := run(angry, ToolEscalate, `{"summary": "Ноутбук не включается", "reason": "angry_user", "priority": "critical"}`)
		if !strings.Contains(out, "приоритет высокий") || !strings.Contains(out, "1 час") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("cannot escalate other user's ticket", func(t *testing.T) {
		out := run(demo, ToolEscalate, `{"ticket_id": "TCK-1004", "summary": "x", "reason": "user_request"}`)
		if !strings.Contains(out, "не найдена") {
			t.Errorf("output:\n%s", out)
		}
		tk, err := repo.Get(context.Background(), "other-user", 1004, 10)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Escalated {
			t.Error("other user's ticket was escalated")
		}
	})

	t.Run("no user in context is an error", func(t *testing.T) {
		tl := findTool(t, tools, ToolGetStatus)
		if _, err := tl.InvokableRun(context.Background(), `{"ticket_id": "TCK-1002"}`); err == nil {
			t.Error("want error without session")
		}
	})
}

func toolRunner(t *testing.T, tools []tool.BaseTool) func(ctx context.Context, name, args string) string {
	return func(ctx context.Context, name, args string) string {
		t.Helper()
		out, err := findTool(t, tools, name).InvokableRun(ctx, args)
		if err != nil {
			t.Fatalf("%s(%s): %v", name, args, err)
		}
		return out
	}
}

func findTool(t *testing.T, tools []tool.BaseTool, name string) tool.InvokableTool {
	t.Helper()
	for _, tl := range tools {
		info, err := tl.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if info.Name == name {
			return tl.(tool.InvokableTool)
		}
	}
	t.Fatalf("tool %s not found", name)
	return nil
}
