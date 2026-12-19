package kb

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/schema"

	"service-desk-agent/internal/dbtest"
)

// fakeEmbedder кодирует текст в one-hot вектор по ключевому слову:
// тексты с одним ключевым словом совпадают (score 1), с разными — ортогональны (score 0).
type fakeEmbedder struct {
	keywords []string
	calls    int
	texts    int
}

func (f *fakeEmbedder) EmbedStrings(_ context.Context, texts []string, _ ...embedding.Option) ([][]float64, error) {
	f.calls++
	f.texts += len(texts)
	out := make([][]float64, len(texts))
	for i, t := range texts {
		v := make([]float64, Dimensions)
		v[Dimensions-1] = 0.01 // чтобы вектор без ключевых слов не был нулевым
		for k, kw := range f.keywords {
			if strings.Contains(t, kw) {
				v[k] = 1
			}
		}
		out[i] = v
	}
	return out, nil
}

func doc(id, content string) *schema.Document {
	return &schema.Document{ID: id, Content: content, MetaData: map[string]any{
		MetaSource: strings.Split(id, "#")[0], MetaTitle: "T", MetaSection: "S " + id,
	}}
}

func TestStore(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPool(t)
	emb := &fakeEmbedder{keywords: []string{"vpn", "пароль", "принтер"}}
	store := NewStore(pool, emb, StoreConfig{Model: "fake", DocPrefix: "passage: ", QueryPrefix: "query: "})

	docs := []*schema.Document{
		doc("vpn.md#0", "настройка vpn"),
		doc("password.md#0", "сброс пароль"),
		doc("printer.md#0", "принтер не печатает"),
	}

	t.Run("store embeds all new chunks", func(t *testing.T) {
		ids, err := store.Store(ctx, docs)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != 3 || emb.texts != 3 {
			t.Fatalf("ids=%v embedded=%d, want 3 and 3", ids, emb.texts)
		}
	})

	t.Run("unchanged chunks are not re-embedded", func(t *testing.T) {
		before := emb.texts
		changed := doc("printer.md#0", "принтер замятие бумаги")
		if _, err := store.Store(ctx, []*schema.Document{docs[0], docs[1], changed}); err != nil {
			t.Fatal(err)
		}
		if got := emb.texts - before; got != 1 {
			t.Fatalf("embedded %d texts, want 1 (only the changed chunk)", got)
		}
	})

	t.Run("model change re-embeds everything", func(t *testing.T) {
		before := emb.texts
		other := NewStore(pool, emb, StoreConfig{Model: "fake-v2", DocPrefix: "passage: ", QueryPrefix: "query: "})
		if _, err := other.Store(ctx, docs); err != nil {
			t.Fatal(err)
		}
		if got := emb.texts - before; got != 3 {
			t.Fatalf("embedded %d texts, want 3", got)
		}
	})

	t.Run("retrieve ranks by similarity and applies threshold", func(t *testing.T) {
		got, err := store.Retrieve(ctx, "не работает vpn", retriever.WithTopK(3))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 || got[0].ID != "vpn.md#0" || got[0].Score() < 0.99 {
			t.Fatalf("got %s", describe(got))
		}
		if MetaString(got[0], MetaSource) != "vpn.md" || MetaString(got[0], MetaSection) != "S vpn.md#0" {
			t.Fatalf("metadata lost: %v", got[0].MetaData)
		}

		got, err = store.Retrieve(ctx, "не работает vpn", retriever.WithScoreThreshold(0.5))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != "vpn.md#0" {
			t.Fatalf("with threshold got %s, want only vpn.md#0", describe(got))
		}
	})

	t.Run("prune removes chunks not in the list", func(t *testing.T) {
		n, err := store.Prune(ctx, []string{"vpn.md#0", "password.md#0"})
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("pruned %d, want 1", n)
		}
		got, err := store.Retrieve(ctx, "принтер", retriever.WithTopK(10))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range got {
			if d.ID == "printer.md#0" {
				t.Fatal("printer.md#0 still present after prune")
			}
		}
	})

	t.Run("wrong dimensions are rejected", func(t *testing.T) {
		bad := NewStore(pool, embedderFunc(func(n int) [][]float64 {
			out := make([][]float64, n)
			for i := range out {
				out[i] = make([]float64, 3)
			}
			return out
		}), StoreConfig{Model: "bad"})
		_, err := bad.Store(ctx, []*schema.Document{doc("x.md#0", "x")})
		if err == nil || !strings.Contains(err.Error(), "dimensions") {
			t.Fatalf("err = %v, want dimensions error", err)
		}
	})
}

type embedderFunc func(n int) [][]float64

func (f embedderFunc) EmbedStrings(_ context.Context, texts []string, _ ...embedding.Option) ([][]float64, error) {
	return f(len(texts)), nil
}

func describe(docs []*schema.Document) string {
	parts := make([]string, len(docs))
	for i, d := range docs {
		parts[i] = fmt.Sprintf("%s(%.2f)", d.ID, d.Score())
	}
	return "[" + strings.Join(parts, " ") + "]"
}
