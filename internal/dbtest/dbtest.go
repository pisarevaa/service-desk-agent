// Package dbtest создает временные базы для интеграционных тестов.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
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
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Skipf("app-db недоступна (%v): запустите make up", err)
	}
	defer admin.Close(ctx)

	var b [4]byte
	_, _ = rand.Read(b[:])
	name := "test_" + hex.EncodeToString(b[:])
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create test db: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), url)
		if err != nil {
			t.Logf("drop test db: %v", err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Logf("drop test db: %v", err)
		}
	})

	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	testURL := strings.Replace(url, "/"+cfg.Database+"?", "/"+name+"?", 1)

	// Расширение создаем до db.Open: он регистрирует тип vector при подключении.
	c, err := pgx.Connect(ctx, testURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector"); err != nil {
		t.Fatal(err)
	}
	c.Close(ctx)

	pool, err := db.Open(ctx, testURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
