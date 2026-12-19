// Package web — веб-чат с агентом на HTMX: лента диалога, выбор пользователя,
// новая сессия, оценки 👍/👎 в Langfuse и просмотр статей базы знаний.
package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/session"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Responder отвечает на сообщения (реализует agent.Agent).
type Responder interface {
	Handle(ctx context.Context, s session.Info, text string) (*agent.Reply, error)
}

// Scorer отправляет оценки трейсов (реализует observability.LangfuseAPI).
type Scorer interface {
	CreateScore(ctx context.Context, s observability.Score) error
}

// User — демо-пользователь. Входа нет: пользователь выбирается в шапке чата.
type User struct {
	ID   string
	Hint string
}

// DefaultUsers — пользователи из демо-данных (миграция 0003_demo_tickets.sql).
var DefaultUsers = []User{
	{ID: "demo-user", Hint: "заявки TCK-1001…1003"},
	{ID: "other-user", Hint: "заявка TCK-1004"},
}

// Имена scores в Langfuse.
const (
	ScoreUserFeedback = "user_feedback"
	maxMessageRunes   = 2000
	maxCommentRunes   = 500
	cookieUser        = "sd_user"
	cookieSession     = "sd_session"
)

// Config — зависимости веб-интерфейса.
type Config struct {
	Agent  Responder
	Scorer Scorer // nil — оценки не отправляются
	// TraceURL и SessionURL строят ссылки на Langfuse; nil — ссылок нет.
	TraceURL   func(traceID string) string
	SessionURL func(sessionID string) string
	KBDir      string
	Users      []User
	// Timeout — сколько ждать ответа агента.
	Timeout time.Duration
}

// Server — HTTP-обработчик чата.
type Server struct {
	cfg         Config
	tmpl        *template.Template
	transcripts *transcripts
	mux         *http.ServeMux
	bg          sync.WaitGroup
}

func New(cfg Config) (*Server, error) {
	if cfg.Agent == nil {
		return nil, errors.New("web: agent is required")
	}
	if len(cfg.Users) == 0 {
		cfg.Users = DefaultUsers
	}
	if cfg.KBDir == "" {
		cfg.KBDir = "kb"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 3 * time.Minute
	}

	tmpl, err := template.New("").Funcs(template.FuncMap{
		"markdown": func(s string) template.HTML { return renderMarkdown(linkKB(s)) },
		"seconds":  func(d time.Duration) string { return fmt.Sprintf("%.1f с", d.Seconds()) },
		"truncate": truncate,
	}).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}

	s := &Server{
		cfg:         cfg,
		tmpl:        tmpl,
		transcripts: newTranscripts(2*time.Hour, 100),
		mux:         http.NewServeMux(),
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	s.mux.HandleFunc("GET /{$}", s.index)
	s.mux.HandleFunc("POST /chat", s.chat)
	s.mux.HandleFunc("POST /feedback", s.feedback)
	s.mux.HandleFunc("POST /new", s.newSession)
	s.mux.HandleFunc("POST /user", s.switchUser)
	s.mux.HandleFunc("GET /kb/{file}", s.kbArticle)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// Wait дожидается фоновой отправки scores (при остановке сервера и в тестах).
func (s *Server) Wait() { s.bg.Wait() }

// --- представления ---

type pageData struct {
	User       string
	Users      []User
	SessionID  string
	SessionURL string
	Turns      []turnView
}

type turnView struct {
	Turn
	TraceURL      string
	FeedbackError string
	// Sources — статьи, которые вернул search_kb. Берем из результатов инструмента,
	// а не из текста ответа: модель не всегда ставит ссылки сама.
	Sources []string
}

// sourceRe находит источник во фрагменте, который вернул search_kb: «(источник: vpn.md, ...».
var sourceRe = regexp.MustCompile(`\(источник: ([a-z0-9-]+\.md),`)

func sources(calls []agent.ToolCall) []string {
	var out []string
	for _, c := range calls {
		if c.Name != "search_kb" {
			continue
		}
		for _, m := range sourceRe.FindAllStringSubmatch(c.Result, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

func (s *Server) view(t Turn) turnView {
	v := turnView{Turn: t, Sources: sources(t.Reply.ToolCalls)}
	if s.cfg.TraceURL != nil && t.Reply.TraceID != "" {
		v.TraceURL = s.cfg.TraceURL(t.Reply.TraceID)
	}
	return v
}

// --- обработчики ---

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	info := s.session(w, r)
	data := pageData{User: info.UserID, Users: s.cfg.Users, SessionID: info.SessionID}
	if s.cfg.SessionURL != nil {
		data.SessionURL = s.cfg.SessionURL(info.SessionID)
	}
	for _, t := range s.transcripts.Turns(info.UserID, info.SessionID) {
		data.Turns = append(data.Turns, s.view(t))
	}
	s.render(w, "index", data)
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	info := s.session(w, r)
	text := strings.TrimSpace(r.FormValue("message"))
	if text == "" {
		http.Error(w, "Пустое сообщение", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(text) > maxMessageRunes {
		http.Error(w, fmt.Sprintf("Сообщение длиннее %d символов", maxMessageRunes), http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Timeout)
	defer cancel()
	turn := Turn{User: text, At: time.Now()}
	reply, err := s.cfg.Agent.Handle(ctx, info, text)
	turn.Duration = time.Since(turn.At)
	if err != nil {
		log.Printf("chat: user=%s session=%s: %v", info.UserID, info.SessionID, err)
		turn.Error = "Не получилось получить ответ. Попробуйте еще раз или напишите на support@example.com."
	} else {
		turn.Reply = *reply
		s.scoreClassification(turn)
	}
	s.transcripts.Add(info.UserID, info.SessionID, turn)
	s.render(w, "reply", s.view(turn))
}

func (s *Server) feedback(w http.ResponseWriter, r *http.Request) {
	info := s.session(w, r)
	value := r.FormValue("value")
	if value != "up" && value != "down" {
		http.Error(w, "value: up или down", http.StatusBadRequest)
		return
	}
	comment := truncate(strings.TrimSpace(r.FormValue("comment")), maxCommentRunes)
	if value == "up" {
		comment = ""
	}
	turn, ok := s.transcripts.SetFeedback(info.UserID, info.SessionID, r.FormValue("trace_id"),
		Feedback{Value: value, Comment: comment})
	if !ok {
		http.Error(w, "Ответ не найден в этом диалоге", http.StatusNotFound)
		return
	}

	v := s.view(turn)
	if s.cfg.Scorer != nil {
		score := observability.Score{
			ID:        observability.ScoreID(turn.Reply.TraceID, ScoreUserFeedback),
			TraceID:   turn.Reply.TraceID,
			Name:      ScoreUserFeedback,
			Value:     map[string]int{"up": 1, "down": 0}[value],
			DataType:  observability.ScoreBoolean,
			Comment:   comment,
			Timestamp: turn.At, // тот же ID, имя и дата — Langfuse перезапишет оценку, а не добавит вторую
		}
		if err := s.cfg.Scorer.CreateScore(r.Context(), score); err != nil {
			log.Printf("feedback score: %v", err)
			v.FeedbackError = "Не удалось отправить оценку в Langfuse"
		}
	}
	s.render(w, "feedback", v)
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request) {
	info := s.session(w, r)
	s.setCookies(w, info.UserID, newSessionID())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) switchUser(w http.ResponseWriter, r *http.Request) {
	user := r.FormValue("user")
	if !s.knownUser(user) {
		http.Error(w, "Неизвестный пользователь", http.StatusBadRequest)
		return
	}
	s.setCookies(w, user, newSessionID())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var kbFileRe = regexp.MustCompile(`^[a-z0-9-]+\.md$`)

func (s *Server) kbArticle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if !kbFileRe.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(filepath.Join(s.cfg.KBDir, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, "kb", struct {
		Name string
		HTML template.HTML
	}{name, renderMarkdown(string(data))})
}

// --- оценки классификации ---

// scoreClassification отправляет классификацию обращения как категориальные scores
// и результат проверки ответа (guard_retry): в Langfuse по ним можно фильтровать трейсы,
// например найти всех раздраженных пользователей или ответы, которые пришлось переделывать.
func (s *Server) scoreClassification(t Turn) {
	if s.cfg.Scorer == nil || t.Reply.TraceID == "" {
		return
	}
	guard := observability.Score{
		ID:        observability.ScoreID(t.Reply.TraceID, agent.ScoreGuardRetry),
		TraceID:   t.Reply.TraceID,
		Name:      agent.ScoreGuardRetry,
		Value:     0,
		DataType:  observability.ScoreBoolean,
		Comment:   strings.Join(t.Reply.Corrections, ", "),
		Timestamp: t.At,
	}
	if len(t.Reply.Corrections) > 0 {
		guard.Value = 1
	}
	c := t.Reply.Classification
	values := []struct{ name, value string }{
		{"intent", c.Intent}, {"category", c.Category}, {"priority", c.Priority}, {"sentiment", c.Sentiment},
	}
	s.bg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.cfg.Scorer.CreateScore(ctx, guard); err != nil {
			log.Printf("guard score: %v", err)
			return
		}
		for _, v := range values {
			if v.value == "" {
				continue
			}
			err := s.cfg.Scorer.CreateScore(ctx, observability.Score{
				ID:        observability.ScoreID(t.Reply.TraceID, v.name),
				TraceID:   t.Reply.TraceID,
				Name:      v.name,
				Value:     v.value,
				DataType:  observability.ScoreCategorical,
				Comment:   "классификатор",
				Timestamp: t.At,
			})
			if err != nil {
				log.Printf("classification score %s: %v", v.name, err)
				return
			}
		}
	})
}

// --- сессия в cookies ---

var sessionIDRe = regexp.MustCompile(`^web-[0-9a-f]{16}$`)

// session читает пользователя и сессию из cookies, при необходимости выдает новые.
func (s *Server) session(w http.ResponseWriter, r *http.Request) session.Info {
	user, sid := "", ""
	if c, err := r.Cookie(cookieUser); err == nil && s.knownUser(c.Value) {
		user = c.Value
	}
	if c, err := r.Cookie(cookieSession); err == nil && sessionIDRe.MatchString(c.Value) {
		sid = c.Value
	}
	if user == "" || sid == "" {
		if user == "" {
			user = s.cfg.Users[0].ID
		}
		sid = newSessionID()
		s.setCookies(w, user, sid)
	}
	return session.Info{UserID: user, SessionID: sid}
}

func (s *Server) setCookies(w http.ResponseWriter, user, sid string) {
	for name, value := range map[string]string{cookieUser: user, cookieSession: sid} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: value, Path: "/", HttpOnly: true,
			// Lax: браузер не отправит cookies с POST с чужого сайта.
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func (s *Server) knownUser(id string) bool {
	return slices.ContainsFunc(s.cfg.Users, func(u User) bool { return u.ID == id })
}

func newSessionID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "web-" + hex.EncodeToString(b)
}

// --- вспомогательное ---

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}
