package kb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("vpn.md", "# VPN\n\nВступление.\n\n## Подключение\n\nАдрес vpn.example.com.\n\n## Проблемы\n\nПроверьте пароль.\n")
	write("sub/empty-intro.md", "# Без вступления\n\n## Раздел\n\nТекст.\n")
	write("notes.txt", "не markdown")

	chunks, err := LoadDir(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	type want struct{ id, source, title, section, contains string }
	wants := []want{
		{"sub/empty-intro.md#1", "sub/empty-intro.md", "Без вступления", "Раздел", "Текст."},
		{"vpn.md#0", "vpn.md", "VPN", "", "Вступление."},
		{"vpn.md#1", "vpn.md", "VPN", "Подключение", "vpn.example.com"},
		{"vpn.md#2", "vpn.md", "VPN", "Проблемы", "Проверьте пароль."},
	}
	if len(chunks) != len(wants) {
		for _, c := range chunks {
			t.Logf("chunk %s %v %q", c.ID, c.MetaData, c.Content)
		}
		t.Fatalf("got %d chunks, want %d", len(chunks), len(wants))
	}
	for i, w := range wants {
		c := chunks[i]
		if c.ID != w.id || MetaString(c, MetaSource) != w.source ||
			MetaString(c, MetaTitle) != w.title || MetaString(c, MetaSection) != w.section ||
			!strings.Contains(c.Content, w.contains) {
			t.Errorf("chunk %d = {%s %v %q}, want %+v", i, c.ID, c.MetaData, c.Content, w)
		}
	}
}
