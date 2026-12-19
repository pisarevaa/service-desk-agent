// Команда migrate применяет миграции к базе приложения (APP_DB_URL).
package main

import (
	"context"
	"fmt"
	"log"

	"service-desk-agent/internal/config"
	"service-desk-agent/internal/db"
)

func main() {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	pool, err := db.Open(ctx, cfg.DB.URL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	applied, err := db.Migrate(ctx, pool)
	if err != nil {
		log.Fatal(err)
	}
	if len(applied) == 0 {
		fmt.Println("Новых миграций нет")
	}
	for _, v := range applied {
		fmt.Println("Применена миграция:", v)
	}
}
