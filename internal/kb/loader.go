// Package kb — база знаний: загрузка статей, хранение векторов в pgvector и поиск.
package kb

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudwego/eino-ext/components/document/transformer/splitter/markdown"
	"github.com/cloudwego/eino/schema"
)

// Ключи метаданных документа.
const (
	MetaSource  = "source"  // путь к статье относительно каталога базы знаний
	MetaTitle   = "title"   // заголовок статьи (# ...)
	MetaSection = "section" // заголовок раздела (## ...)
)

// LoadDir читает все *.md из каталога и режет их на фрагменты по разделам "##".
// ID фрагмента: "<source>#<номер>", номер считается с нуля внутри статьи.
func LoadDir(ctx context.Context, dir string) ([]*schema.Document, error) {
	var articles []*schema.Document
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		articles = append(articles, &schema.Document{
			ID:      rel,
			Content: string(raw),
			MetaData: map[string]any{
				MetaSource: rel,
				MetaTitle:  articleTitle(string(raw)),
			},
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read kb dir: %w", err)
	}
	sort.Slice(articles, func(i, j int) bool { return articles[i].ID < articles[j].ID })

	splitter, err := markdown.NewHeaderSplitter(ctx, &markdown.HeaderConfig{
		Headers: map[string]string{"##": MetaSection},
		IDGenerator: func(_ context.Context, originalID string, splitIndex int) string {
			return fmt.Sprintf("%s#%d", originalID, splitIndex)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create splitter: %w", err)
	}

	var chunks []*schema.Document
	for _, a := range articles {
		parts, err := splitter.Transform(ctx, []*schema.Document{a})
		if err != nil {
			return nil, fmt.Errorf("split %s: %w", a.ID, err)
		}
		for _, p := range parts {
			if strings.TrimSpace(stripHeaders(p.Content)) == "" {
				continue // фрагмент только из заголовка
			}
			// Сплиттер может не копировать метаданные исходного документа: дополним.
			if p.MetaData == nil {
				p.MetaData = map[string]any{}
			}
			for k, v := range a.MetaData {
				if _, ok := p.MetaData[k]; !ok {
					p.MetaData[k] = v
				}
			}
			chunks = append(chunks, p)
		}
	}
	return chunks, nil
}

// articleTitle возвращает текст первого заголовка "# ".
func articleTitle(content string) string {
	for line := range strings.Lines(content) {
		if title, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(title)
		}
	}
	return ""
}

// stripHeaders убирает строки-заголовки markdown.
func stripHeaders(content string) string {
	var b strings.Builder
	for line := range strings.Lines(content) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// MetaString возвращает строковое значение метаданных документа.
func MetaString(doc *schema.Document, key string) string {
	s, _ := doc.MetaData[key].(string)
	return s
}
