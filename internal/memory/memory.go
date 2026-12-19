// Package memory хранит историю диалога в рамках сессии.
package memory

import (
	"sync"
	"time"

	"github.com/cloudwego/eino/schema"
)

// Store — история сообщений по session_id.
type Store interface {
	// Load возвращает копию истории сессии (пустую, если ее нет).
	Load(sessionID string) []*schema.Message
	// Append добавляет сообщения в конец истории.
	Append(sessionID string, msgs ...*schema.Message)
}

// InMemory — история в памяти процесса. Хранит последние MaxMessages сообщений
// каждой сессии и забывает сессии, неактивные дольше TTL.
// Подходит для демо: после перезапуска сервера история теряется.
type InMemory struct {
	MaxMessages int
	TTL         time.Duration

	mu       sync.Mutex
	sessions map[string]*entry
	now      func() time.Time
}

type entry struct {
	msgs     []*schema.Message
	lastSeen time.Time
}

// NewInMemory создает хранилище с лимитом сообщений на сессию и временем жизни сессии.
func NewInMemory(maxMessages int, ttl time.Duration) *InMemory {
	return &InMemory{MaxMessages: maxMessages, TTL: ttl, sessions: map[string]*entry{}, now: time.Now}
}

func (m *InMemory) Load(sessionID string) []*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evictLocked()

	e, ok := m.sessions[sessionID]
	if !ok {
		return nil
	}
	e.lastSeen = m.now()
	out := make([]*schema.Message, len(e.msgs))
	copy(out, e.msgs)
	return out
}

func (m *InMemory) Append(sessionID string, msgs ...*schema.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evictLocked()

	e, ok := m.sessions[sessionID]
	if !ok {
		e = &entry{}
		m.sessions[sessionID] = e
	}
	e.msgs = append(e.msgs, msgs...)
	if m.MaxMessages > 0 && len(e.msgs) > m.MaxMessages {
		e.msgs = append([]*schema.Message(nil), e.msgs[len(e.msgs)-m.MaxMessages:]...)
	}
	e.lastSeen = m.now()
}

func (m *InMemory) evictLocked() {
	if m.TTL <= 0 {
		return
	}
	cutoff := m.now().Add(-m.TTL)
	for id, e := range m.sessions {
		if e.lastSeen.Before(cutoff) {
			delete(m.sessions, id)
		}
	}
}
