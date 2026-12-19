// Package session передает через context, кто ведет диалог.
//
// Инструменты агента берут пользователя отсюда, а не из аргументов модели:
// иначе модель (или пользователь через prompt injection) могла бы прочитать
// чужую заявку или создать заявку от чужого имени.
package session

import (
	"context"
	"errors"
)

// Info — участник и диалог.
type Info struct {
	UserID    string
	SessionID string // совпадает с session_id трейса в Langfuse
}

type ctxKey struct{}

// ErrNoUser — в context нет пользователя.
var ErrNoUser = errors.New("session: no user in context")

// With кладет информацию о сессии в context.
func With(ctx context.Context, info Info) context.Context {
	return context.WithValue(ctx, ctxKey{}, info)
}

// From достает информацию о сессии. Ошибка, если пользователь не задан.
func From(ctx context.Context) (Info, error) {
	info, ok := ctx.Value(ctxKey{}).(Info)
	if !ok || info.UserID == "" {
		return Info{}, ErrNoUser
	}
	return info, nil
}
