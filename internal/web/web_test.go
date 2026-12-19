package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"service-desk-agent/internal/agent"
	"service-desk-agent/internal/observability"
	"service-desk-agent/internal/session"
)

type fakeAgent struct {
	mu    sync.Mutex
	calls []session.Info
	reply agent.Reply
	err   error
}

func (f *fakeAgent) Handle(_ context.Context, s session.Info, _ string) (*agent.Reply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
	if f.err != nil {
		return nil, f.err
	}
	r := f.reply
	return &r, nil
}

type fakeScorer struct {
	mu     sync.Mutex
	scores []observability.Score
}

func (f *fakeScorer) CreateScore(_ context.Context, s observability.Score) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scores = append(f.scores, s)
	return nil
}

func (f *fakeScorer) byName(name string) []observability.Score {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []observability.Score
	for _, s := range f.scores {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

const traceID = "0123456789abcdef0123456789abcdef"

type client struct {
	t       *testing.T
	srv     *Server
	cookies []*http.Cookie
}

func (c *client) do(method, target string, form url.Values) *httptest.ResponseRecorder {
	c.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	for _, ck := range c.cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.srv.ServeHTTP(rec, req)
	if set := rec.Result().Cookies(); len(set) > 0 {
		c.cookies = set
	}
	return rec
}

func (c *client) cookie(name string) string {
	for _, ck := range c.cookies {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

func newTestServer(t *testing.T, a *fakeAgent, sc *fakeScorer) *client {
	t.Helper()
	// Типизированный nil в интерфейсе не равен nil: без оценщика передаем настоящий nil.
	var scorer Scorer
	if sc != nil {
		scorer = sc
	}
	srv, err := New(Config{
		Agent:      a,
		Scorer:     scorer,
		TraceURL:   func(id string) string { return "http://lf/traces/" + id },
		SessionURL: func(id string) string { return "http://lf/sessions/" + id },
		KBDir:      "../../kb",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, srv: srv}
}

func TestChatFlow(t *testing.T) {
	a := &fakeAgent{reply: agent.Reply{
		Prompts: []observability.PromptRef{{Name: "support-agent-system", Version: 4}, {Name: "support-agent-classifier"}},
		Text:    "**Отключите** сторонние VPN [vpn.md]. <script>alert(1)</script> [x](javascript:alert(1))",
		TraceID: traceID,
		Classification: agent.Classification{
			Intent: "question", Category: "vpn", Priority: "medium", Sentiment: "neutral",
		},
		ToolCalls: []agent.ToolCall{{Name: "search_kb", Arguments: `{"query":"vpn"}`,
			Result: "[1] VPN / Частые проблемы (источник: vpn.md, релевантность: 0.87)\n...\n\n" +
				"[2] VPN (источник: vpn.md, релевантность: 0.85)\n...\n\n" +
				"[3] Пароль (источник: password-reset.md, релевантность: 0.81)\n..."}},
	}}
	sc := &fakeScorer{}
	c := newTestServer(t, a, sc)

	rec := c.do("GET", "/", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Здравствуйте") {
		t.Fatalf("index: %d", rec.Code)
	}
	user, sid := c.cookie(cookieUser), c.cookie(cookieSession)
	if user != "demo-user" || !sessionIDRe.MatchString(sid) {
		t.Fatalf("cookies: user=%q session=%q", user, sid)
	}

	rec = c.do("POST", "/chat", url.Values{"message": {"Не работает VPN"}})
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("chat: %d %s", rec.Code, body)
	}
	for _, want := range []string{
		"<strong>Отключите</strong>",
		`<a href="/kb/vpn.md">vpn.md</a>`,
		"search_kb",
		"http://lf/traces/" + traceID,
		"question · vpn · medium · neutral",
		"· промпт v4",
		"<code>support-agent-system</code> v4, <code>support-agent-classifier</code> (текст из кода",
		`Источники: <a href="/kb/vpn.md" target="_blank" rel="noopener">vpn.md</a>, <a href="/kb/password-reset.md"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reply has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "javascript:") {
		t.Errorf("unsafe HTML in reply:\n%s", body)
	}
	if got := a.calls[0]; got.UserID != "demo-user" || got.SessionID != sid {
		t.Errorf("agent got session %+v", got)
	}

	c.srv.Wait()
	for _, name := range []string{"intent", "category", "priority", "sentiment"} {
		s := sc.byName(name)
		if len(s) != 1 || s[0].DataType != observability.ScoreCategorical || s[0].TraceID != traceID ||
			s[0].ID != traceID+"-"+name {
			t.Errorf("score %s: %+v", name, s)
		}
	}
	if g := sc.byName(agent.ScoreGuardRetry); len(g) != 1 || g[0].Value != 0 || g[0].DataType != observability.ScoreBoolean {
		t.Errorf("guard score: %+v", g)
	}
	if strings.Contains(body, "ответ исправлен") {
		t.Error("reply without corrections is marked as corrected")
	}

	// История видна после перезагрузки страницы.
	if body := c.do("GET", "/", nil).Body.String(); !strings.Contains(body, "Не работает VPN") ||
		!strings.Contains(body, "/kb/vpn.md") {
		t.Error("history is not rendered on index")
	}

	// 👍, затем 👎 с комментарием: тот же ID и timestamp, чтобы Langfuse перезаписал score.
	rec = c.do("POST", "/feedback?trace_id="+traceID+"&value=up", url.Values{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "vote chosen") {
		t.Fatalf("feedback up: %d %s", rec.Code, rec.Body.String())
	}
	rec = c.do("POST", "/feedback", url.Values{"trace_id": {traceID}, "value": {"down"}, "comment": {"не помогло"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Комментарий: не помогло") {
		t.Fatalf("feedback down: %d %s", rec.Code, rec.Body.String())
	}
	fb := sc.byName(ScoreUserFeedback)
	if len(fb) != 2 || fb[0].Value != 1 || fb[1].Value != 0 || fb[1].Comment != "не помогло" ||
		fb[0].ID != fb[1].ID || !fb[0].Timestamp.Equal(fb[1].Timestamp) || fb[0].Timestamp.IsZero() ||
		fb[0].DataType != observability.ScoreBoolean {
		t.Errorf("feedback scores: %+v", fb)
	}
}

func TestFeedbackOnlyForOwnSession(t *testing.T) {
	a := &fakeAgent{reply: agent.Reply{Text: "ok", TraceID: traceID}}
	sc := &fakeScorer{}
	c := newTestServer(t, a, sc)
	c.do("POST", "/chat", url.Values{"message": {"привет"}})

	// Новый диалог: старый ответ оценить уже нельзя.
	if rec := c.do("POST", "/new", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("new: %d", rec.Code)
	}
	if rec := c.do("POST", "/feedback?trace_id="+traceID+"&value=up", url.Values{}); rec.Code != 404 {
		t.Errorf("feedback for other session: %d", rec.Code)
	}
	if rec := c.do("POST", "/feedback?trace_id=deadbeef&value=up", url.Values{}); rec.Code != 404 {
		t.Errorf("feedback for unknown trace: %d", rec.Code)
	}
	if len(sc.byName(ScoreUserFeedback)) != 0 {
		t.Error("score sent for foreign trace")
	}
}

func TestSwitchUserAndValidation(t *testing.T) {
	a := &fakeAgent{reply: agent.Reply{Text: "ok", TraceID: traceID}}
	c := newTestServer(t, a, nil)
	c.do("GET", "/", nil)
	oldSession := c.cookie(cookieSession)

	if rec := c.do("POST", "/user", url.Values{"user": {"other-user"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("switch user: %d", rec.Code)
	}
	if c.cookie(cookieUser) != "other-user" || c.cookie(cookieSession) == oldSession {
		t.Errorf("after switch: user=%q session=%q", c.cookie(cookieUser), c.cookie(cookieSession))
	}
	if rec := c.do("POST", "/user", url.Values{"user": {"admin"}}); rec.Code != 400 {
		t.Errorf("unknown user: %d", rec.Code)
	}
	if rec := c.do("POST", "/chat", url.Values{"message": {"  "}}); rec.Code != 400 {
		t.Errorf("empty message: %d", rec.Code)
	}
	if rec := c.do("POST", "/chat", url.Values{"message": {strings.Repeat("я", maxMessageRunes+1)}}); rec.Code != 400 {
		t.Errorf("long message: %d", rec.Code)
	}
	if len(a.calls) != 0 {
		t.Errorf("agent called %d times on invalid input", len(a.calls))
	}

	// Подделанная cookie пользователя заменяется пользователем по умолчанию.
	c.cookies = []*http.Cookie{{Name: cookieUser, Value: "admin"}, {Name: cookieSession, Value: "web-0123456789abcdef"}}
	c.do("POST", "/chat", url.Values{"message": {"привет"}})
	if got := a.calls[len(a.calls)-1]; got.UserID != "demo-user" {
		t.Errorf("forged user cookie accepted: %+v", got)
	}
}

func TestAgentError(t *testing.T) {
	c := newTestServer(t, &fakeAgent{err: errors.New("boom")}, nil)
	rec := c.do("POST", "/chat", url.Values{"message": {"привет"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Не получилось получить ответ") ||
		strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("error reply: %d %s", rec.Code, rec.Body.String())
	}
}

func TestKBArticle(t *testing.T) {
	c := newTestServer(t, &fakeAgent{}, nil)
	rec := c.do("GET", "/kb/vpn.md", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<h1>Удаленный доступ через VPN</h1>") {
		t.Errorf("kb article: %d", rec.Code)
	}
	for _, path := range []string{"/kb/missing.md", "/kb/..%2Fgo.mod", "/kb/VPN.md"} {
		if rec := c.do("GET", path, nil); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := c.do("GET", "/static/htmx.min.js", nil); rec.Code != 200 {
		t.Errorf("static: %d", rec.Code)
	}
}

func TestLinkKB(t *testing.T) {
	cases := map[string]string{
		"см. [vpn.md]":                    "см. [vpn.md](/kb/vpn.md)",
		"[vpn.md], [email.md].":           "[vpn.md](/kb/vpn.md), [email.md](/kb/email.md).",
		"[здесь](password-reset.md)":      "[здесь](/kb/password-reset.md)",
		"[vpn.md](https://x.example/vpn)": "[vpn.md](https://x.example/vpn)",
		"[Readme.MD]":                     "[Readme.MD]",
	}
	for in, want := range cases {
		if got := linkKB(in); got != want {
			t.Errorf("linkKB(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatShowsCorrections(t *testing.T) {
	a := &fakeAgent{reply: agent.Reply{
		Text: "Обращение передано, заявка TCK-1200.", TraceID: traceID,
		Classification: agent.Classification{Intent: "new_request", Priority: "critical"},
		Corrections:    []string{agent.RuleCriticalNotEscalated},
	}}
	sc := &fakeScorer{}
	c := newTestServer(t, a, sc)
	c.do("GET", "/", nil)
	body := c.do("POST", "/chat", url.Values{"message": {"Ввел пароль на странном сайте"}}).Body.String()
	for _, want := range []string{"· ответ исправлен", "<code>critical_not_escalated</code>"} {
		if !strings.Contains(body, want) {
			t.Errorf("reply has no %q:\n%s", want, body)
		}
	}
	c.srv.Wait()
	if g := sc.byName(agent.ScoreGuardRetry); len(g) != 1 || g[0].Value != 1 || g[0].Comment != agent.RuleCriticalNotEscalated {
		t.Errorf("guard score: %+v", g)
	}
}
