// Package dbtest создает временные базы для интеграционных тестов.
package dbtest

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"service-desk-agent/internal/db"
)

// DefaultURL — app-db из docker-compose.yml.
const DefaultURL = "postgres://agent:agent@localhost:5433/service_desk?sslmode=disable"

// NewPool создает временную базу в app-db, включает pgvector, применяет
// миграции и удаляет базу после теста. Если app-db недоступна, тест пропускается.
func NewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	url := os.Getenv("APP_DB_URL")
	if url == "" {
		url = DefaultURL
	}
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Skipf("app-db недоступна (%v): запустите make up", err)
	}
	c.Close(ctx)

	testURL, drop, err := db.CreateTemp(ctx, url, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(context.Background()); err != nil {
			t.Log(err)
		}
	})

	pool, err := db.Open(ctx, testURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
