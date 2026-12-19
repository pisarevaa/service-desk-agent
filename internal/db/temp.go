package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CreateTemp создает на сервере из url временную базу <prefix>_<случайный суффикс>
// с pgvector и миграциями. Возвращает адрес новой базы и функцию удаления.
// Нужна интеграционным тестам и прогонам оценки, чтобы не трогать рабочие данные.
func CreateTemp(ctx context.Context, url, prefix string) (tempURL string, drop func(context.Context) error, err error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return "", nil, fmt.Errorf("parse db url: %w", err)
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	name := prefix + "_" + hex.EncodeToString(b[:])

	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		return "", nil, fmt.Errorf("connect: %w", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		return "", nil, fmt.Errorf("create database %s: %w", name, err)
	}
	drop = func(ctx context.Context) error {
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		return nil
	}
	defer func() {
		if err != nil {
			_ = drop(context.WithoutCancel(ctx))
		}
	}()

	tempURL = strings.Replace(url, "/"+cfg.Database+"?", "/"+name+"?", 1)
	if tempURL == url {
		return "", nil, fmt.Errorf("db url %q: expected /<database>?params", url)
	}

	// Расширение создаем до Open: он регистрирует тип vector при подключении.
	c, err := pgx.Connect(ctx, tempURL)
	if err != nil {
		return "", nil, err
	}
	_, err = c.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector")
	c.Close(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("create extension vector: %w", err)
	}

	pool, err := Open(ctx, tempURL)
	if err != nil {
		return "", nil, err
	}
	defer pool.Close()
	if _, err := Migrate(ctx, pool); err != nil {
		return "", nil, err
	}
	return tempURL, drop, nil
}
