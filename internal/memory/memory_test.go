package memory

import (
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

func TestInMemory(t *testing.T) {
	now := time.Unix(0, 0)
	m := NewInMemory(3, time.Hour)
	m.now = func() time.Time { return now }

	m.Append("a", schema.UserMessage("1"), schema.AssistantMessage("2", nil))
	m.Append("a", schema.UserMessage("3"), schema.AssistantMessage("4", nil))
	m.Append("b", schema.UserMessage("x"))

	got := m.Load("a")
	if len(got) != 3 || got[0].Content != "2" || got[2].Content != "4" {
		t.Fatalf("want last 3 messages, got %v", contents(got))
	}

	// Load возвращает копию: изменение результата не портит историю.
	got[0] = schema.UserMessage("changed")
	if m.Load("a")[0].Content != "2" {
		t.Fatal("Load must return a copy")
	}

	if len(m.Load("missing")) != 0 {
		t.Fatal("unknown session must be empty")
	}

	// Сессия "b" не используется больше часа и забывается; "a" продлевается чтением.
	now = now.Add(50 * time.Minute)
	m.Load("a")
	now = now.Add(20 * time.Minute)
	if len(m.Load("b")) != 0 {
		t.Fatal("session b must expire")
	}
	if len(m.Load("a")) != 3 {
		t.Fatal("session a must survive")
	}
}

func contents(msgs []*schema.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Content
	}
	return out
}
