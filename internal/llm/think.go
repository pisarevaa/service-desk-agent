package llm

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode"

	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// thinkStripper переносит блок <think>...</think> из Content в ReasoningContent.
//
// Reasoning-модели (DeepSeek R1 и ее дистилляты) пишут рассуждения в начале
// ответа. Часть серверов (например, LM Studio) отдает их прямо в content, а не
// в отдельном поле reasoning_content. Без обертки рассуждения попадали бы
// пользователю и в историю диалога.
//
// Обертка не порождает своих callbacks: их по-прежнему отправляет внутренняя
// модель, поэтому в Langfuse остается одна generation с исходным ответом.
type thinkStripper struct {
	inner model.ToolCallingChatModel
}

var _ model.ToolCallingChatModel = (*thinkStripper)(nil)

func withThinkStripper(m model.ToolCallingChatModel) model.ToolCallingChatModel {
	return &thinkStripper{inner: m}
}

func (t *thinkStripper) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	msg, err := t.inner.Generate(ctx, input, opts...)
	if err != nil || msg == nil || msg.ReasoningContent != "" {
		return msg, err
	}
	msg.ReasoningContent, msg.Content = splitThink(msg.Content)
	return msg, nil
}

func (t *thinkStripper) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	sr, err := t.inner.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return stripThinkStream(sr), nil
}

func (t *thinkStripper) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m, err := t.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return withThinkStripper(m), nil
}

// GetType и IsCallbacksEnabled делегируются внутренней модели, чтобы граф Eino
// не оборачивал узел своими callbacks и в трейсе не было дублей.
func (t *thinkStripper) GetType() string {
	typ, _ := components.GetType(t.inner)
	return typ
}

func (t *thinkStripper) IsCallbacksEnabled() bool {
	return components.IsCallbacksEnabled(t.inner)
}

// splitThink отделяет блок <think> в начале текста от ответа.
func splitThink(content string) (reasoning, answer string) {
	trimmed := strings.TrimLeftFunc(content, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, thinkOpen) {
		return "", content
	}
	thought, after, closed := strings.Cut(trimmed[len(thinkOpen):], thinkClose)
	if !closed {
		return strings.TrimSpace(thought), ""
	}
	return strings.TrimSpace(thought), strings.TrimLeftFunc(after, unicode.IsSpace)
}

type thinkState int

const (
	stateDetect      thinkState = iota // еще не ясно, начинается ли ответ с <think>
	stateInThink                       // внутри блока рассуждений
	stateAfterThink                    // блок закрыт, пропускаем пробелы перед ответом
	statePassthrough                   // дальше текст идет как есть
)

// stripThinkStream делает то же, что splitThink, для потокового ответа:
// теги могут быть разрезаны между чанками.
func stripThinkStream(sr *schema.StreamReader[*schema.Message]) *schema.StreamReader[*schema.Message] {
	out, sw := schema.Pipe[*schema.Message](1)
	go func() {
		defer sw.Close()
		defer sr.Close()

		state := stateDetect
		var buf string // накопленный текст, который еще не отдан

		for {
			chunk, err := sr.Recv()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				sw.Send(nil, err)
				return
			}

			var reasoning, content string
			if chunk.ReasoningContent != "" {
				// Сервер сам отделил рассуждения: ничего не разбираем.
				state = statePassthrough
			}

			text := chunk.Content
		process:
			switch state {
			case stateDetect:
				buf += text
				head := strings.TrimLeftFunc(buf, unicode.IsSpace)
				switch {
				case strings.HasPrefix(head, thinkOpen):
					state, buf, text = stateInThink, "", head[len(thinkOpen):]
					goto process
				case head == "" || strings.HasPrefix(thinkOpen, head):
					// Может оказаться началом <think>, ждем следующий чанк.
				default:
					state, content, buf = statePassthrough, buf, ""
				}
			case stateInThink:
				buf += text
				if end := strings.Index(buf, thinkClose); end >= 0 {
					reasoning = buf[:end]
					state, text, buf = stateAfterThink, buf[end+len(thinkClose):], ""
					goto process
				}
				// Отдаем все, кроме хвоста, который может быть началом </think>.
				keep := partialSuffix(buf, thinkClose)
				reasoning, buf = buf[:len(buf)-keep], buf[len(buf)-keep:]
			case stateAfterThink:
				text = strings.TrimLeftFunc(text, unicode.IsSpace)
				if text != "" {
					state, content = statePassthrough, text
				}
			case statePassthrough:
				content = text
			}

			if !sendChunk(sw, chunk, reasoning, content) {
				return
			}
		}

		// Поток закончился: отдаем то, что придерживали.
		switch state {
		case stateDetect:
			sendChunk(sw, &schema.Message{Role: schema.Assistant}, "", buf)
		case stateInThink:
			sendChunk(sw, &schema.Message{Role: schema.Assistant}, buf, "")
		}
	}()
	return out
}

// sendChunk отправляет копию чанка с новым текстом. Пустые чанки без
// tool calls и метаданных пропускаются. Возвращает false, если читатель закрыл поток.
func sendChunk(sw *schema.StreamWriter[*schema.Message], chunk *schema.Message, reasoning, content string) bool {
	if reasoning == "" && content == "" && chunk.ReasoningContent == "" &&
		len(chunk.ToolCalls) == 0 && chunk.ResponseMeta == nil && len(chunk.Extra) == 0 {
		return true
	}
	out := *chunk
	out.Content = content
	if reasoning != "" {
		out.ReasoningContent = reasoning
	}
	return !sw.Send(&out, nil)
}

// partialSuffix возвращает длину самого длинного суффикса s, который является
// началом tag. Тег из ASCII, поэтому разрез не попадает внутрь UTF-8 символа.
func partialSuffix(s, tag string) int {
	for n := min(len(tag)-1, len(s)); n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
