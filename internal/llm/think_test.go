package llm

import (
	"errors"
	"io"
	"testing"

	"github.com/cloudwego/eino/schema"
)

func TestSplitThink(t *testing.T) {
	tests := []struct {
		name          string
		content       string
		wantReasoning string
		wantContent   string
	}{
		{"with reasoning", "<think>\nдумаю\n</think>\nОтвет", "думаю", "Ответ"},
		{"empty think", "<think>\n</think>\n\nОтвет", "", "Ответ"},
		{"leading whitespace", "  \n<think>x</think>Ответ", "x", "Ответ"},
		{"no think", "Просто ответ", "", "Просто ответ"},
		{"unclosed think", "<think>оборвалось", "оборвалось", ""},
		{"think not at start", "Ответ <think>x</think>", "", "Ответ <think>x</think>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reasoning, content := splitThink(tt.content)
			if reasoning != tt.wantReasoning || content != tt.wantContent {
				t.Errorf("splitThink(%q) = (%q, %q), want (%q, %q)",
					tt.content, reasoning, content, tt.wantReasoning, tt.wantContent)
			}
		})
	}
}

func TestStripThinkStream(t *testing.T) {
	tests := []struct {
		name          string
		chunks        []string
		wantReasoning string
		wantContent   string
	}{
		{"split across chunks", []string{"<thi", "nk>ду", "маю</th", "ink>\nОт", "вет"}, "думаю", "Ответ"},
		{"no think", []string{"Про", "сто ", "ответ"}, "", "Просто ответ"},
		{"short first chunk without think", []string{"О", "к"}, "", "Ок"},
		{"tool call only", []string{""}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sr, sw := schema.Pipe[*schema.Message](len(tt.chunks))
			for _, c := range tt.chunks {
				sw.Send(schema.AssistantMessage(c, nil), nil)
			}
			sw.Close()

			out := stripThinkStream(sr)
			defer out.Close()

			var reasoning, content string
			for {
				msg, err := out.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("recv: %v", err)
				}
				reasoning += msg.ReasoningContent
				content += msg.Content
			}
			if reasoning != tt.wantReasoning || content != tt.wantContent {
				t.Errorf("got (%q, %q), want (%q, %q)", reasoning, content, tt.wantReasoning, tt.wantContent)
			}
		})
	}
}
