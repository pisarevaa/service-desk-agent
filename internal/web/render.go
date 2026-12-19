package web

import (
	"bytes"
	"html/template"
	"regexp"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

// Markdown без сырого HTML: goldmark по умолчанию вырезает HTML из текста
// и не пропускает ссылки javascript:, data: и подобные.
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(html.WithHardWraps()),
)

var (
	// [vpn.md](vpn.md) или [здесь](password-reset.md) — относительная ссылка на статью.
	kbLinkRe = regexp.MustCompile(`\]\(([a-z0-9-]+\.md)\)`)
	// [vpn.md] без ссылки — так агент цитирует источник по промпту.
	kbCiteRe = regexp.MustCompile(`\[([a-z0-9-]+\.md)\]([^(]|$)`)
)

// linkKB превращает упоминания статей базы знаний в ссылки на /kb/<файл>.
func linkKB(text string) string {
	text = kbLinkRe.ReplaceAllString(text, "](/kb/$1)")
	return kbCiteRe.ReplaceAllString(text, "[$1](/kb/$1)$2")
}

// renderMarkdown превращает markdown в безопасный HTML.
func renderMarkdown(text string) template.HTML {
	var buf bytes.Buffer
	if err := md.Convert([]byte(text), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(text))
	}
	return template.HTML(buf.String()) //nolint:gosec // goldmark без WithUnsafe экранирует HTML
}
