package observability

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"service-desk-agent/internal/config"
)

func TestAddPromptLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.EscapedPath() != "/api/public/v2/prompts/support%20agent/versions/2" {
			t.Errorf("request: %s %s", r.Method, r.URL.EscapedPath())
		}
		if u, p, _ := r.BasicAuth(); u != "pk" || p != "sk" {
			t.Errorf("auth: %q %q", u, p)
		}
		body, _ := io.ReadAll(r.Body)
		var got struct{ NewLabels []string }
		if err := json.Unmarshal(body, &got); err != nil || !slices.Equal(got.NewLabels, []string{"production"}) {
			t.Errorf("body: %s", body)
		}
		io.WriteString(w, `{"name":"support agent","version":2,"type":"text","prompt":"текст","labels":["staging","production"]}`)
	}))
	defer srv.Close()

	api := NewLangfuseAPI(config.LangfuseConfig{Host: srv.URL + "/", PublicKey: "pk", SecretKey: "sk"})
	v, err := api.AddPromptLabels(context.Background(), "support agent", 2, []string{"production"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Version != 2 || v.Prompt != "текст" || !slices.Contains(v.Labels, "production") {
		t.Errorf("got %+v", v)
	}
}
