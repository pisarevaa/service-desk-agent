package web

import (
	"sync"
	"time"

	"service-desk-agent/internal/agent"
)

// Turn — одно сообщение пользователя и ответ агента, как их показывает интерфейс.
type Turn struct {
	User     string
	Reply    agent.Reply
	Error    string // если агент не ответил
	At       time.Time
	Duration time.Duration
	Feedback Feedback
}

// Feedback — оценка ответа пользователем.
type Feedback struct {
	Value   string // "", "up", "down"
	Comment string
}

// transcripts хранит ленту диалога для отрисовки страницы. История для модели живет
// отдельно, в памяти агента: там нет трейсов, оценок и ошибок.
type transcripts struct {
	mu       sync.Mutex
	ttl      time.Duration
	maxTurns int
	sessions map[string]*transcript
	now      func() time.Time
}

type transcript struct {
	userID  string
	turns   []Turn
	updated time.Time
}

func newTranscripts(ttl time.Duration, maxTurns int) *transcripts {
	return &transcripts{ttl: ttl, maxTurns: maxTurns, sessions: map[string]*transcript{}, now: time.Now}
}

// Turns возвращает копию ленты сессии пользователя.
func (t *transcripts) Turns(userID, sessionID string) []Turn {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.get(userID, sessionID)
	if tr == nil {
		return nil
	}
	return append([]Turn(nil), tr.turns...)
}

// Add добавляет ход в ленту.
func (t *transcripts) Add(userID, sessionID string, turn Turn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.evict()
	tr := t.get(userID, sessionID)
	if tr == nil {
		tr = &transcript{userID: userID}
		t.sessions[sessionID] = tr
	}
	tr.turns = append(tr.turns, turn)
	if len(tr.turns) > t.maxTurns {
		tr.turns = tr.turns[len(tr.turns)-t.maxTurns:]
	}
	tr.updated = t.now()
}

// SetFeedback сохраняет оценку ответа с трейсом traceID. Оценить можно только ответ
// из своей сессии: так пользователь не поставит score чужому трейсу.
func (t *transcripts) SetFeedback(userID, sessionID, traceID string, fb Feedback) (Turn, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.get(userID, sessionID)
	if tr == nil {
		return Turn{}, false
	}
	for i := range tr.turns {
		if tr.turns[i].Reply.TraceID == traceID && traceID != "" {
			tr.turns[i].Feedback = fb
			tr.updated = t.now()
			return tr.turns[i], true
		}
	}
	return Turn{}, false
}

func (t *transcripts) get(userID, sessionID string) *transcript {
	tr := t.sessions[sessionID]
	if tr == nil || tr.userID != userID || t.now().Sub(tr.updated) > t.ttl {
		return nil
	}
	return tr
}

func (t *transcripts) evict() {
	for id, tr := range t.sessions {
		if t.now().Sub(tr.updated) > t.ttl {
			delete(t.sessions, id)
		}
	}
}
