// Package config загружает настройки приложения из переменных окружения.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config — все настройки приложения.
type Config struct {
	HTTPAddr string

	LLM       LLMConfig
	Embedding EmbeddingConfig
	Langfuse  LangfuseConfig
	DB        DBConfig
}

// LLMConfig — подключение к модели через OpenAI-совместимый endpoint.
// По умолчанию — локальный сервер LM Studio, ключ ему не нужен.
type LLMConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	// Temperature: низкая делает вызовы инструментов стабильнее.
	Temperature float32
}

// EmbeddingConfig — embedding-модель для базы знаний (OpenAI-совместимый /embeddings).
type EmbeddingConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	// Префиксы задачи, которые ожидает модель: multilingual-e5 обучена
	// с "passage: " для документов и "query: " для запросов
	// (у nomic-embed-text это "search_document: " и "search_query: ").
	// Для моделей без префиксов задайте пустые значения.
	DocPrefix   string
	QueryPrefix string
}

// DBConfig — база приложения (PostgreSQL + pgvector).
type DBConfig struct {
	URL string
}

// LangfuseConfig — подключение к Langfuse.
type LangfuseConfig struct {
	Host      string
	PublicKey string
	SecretKey string
	Release   string
	// PromptLabel — какую версию промптов брать из Langfuse Prompt Management (метка версии).
	PromptLabel string
	// PromptCacheTTL — как долго держать промпт в кэше: столько ждать, пока
	// изменение в интерфейсе Langfuse дойдет до агента.
	PromptCacheTTL time.Duration
}

// Load читает .env (если он есть) и переменные окружения.
// Переменные окружения имеют приоритет над .env.
func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}

	cfg := Config{
		HTTPAddr: getEnv("HTTP_ADDR", ":8088"),
		LLM: LLMConfig{
			BaseURL:     getEnv("LLM_BASE_URL", "http://127.0.0.1:1234/v1"),
			APIKey:      os.Getenv("LLM_API_KEY"),
			Model:       getEnv("LLM_MODEL", "google/gemma-3-12b"),
			Temperature: 0.2,
		},
		Embedding: EmbeddingConfig{
			BaseURL:     getEnv("EMBED_BASE_URL", getEnv("LLM_BASE_URL", "http://127.0.0.1:1234/v1")),
			APIKey:      os.Getenv("EMBED_API_KEY"),
			Model:       getEnv("EMBED_MODEL", "text-embedding-multilingual-e5-base"),
			DocPrefix:   lookupEnv("EMBED_DOC_PREFIX", "passage: "),
			QueryPrefix: lookupEnv("EMBED_QUERY_PREFIX", "query: "),
		},
		DB: DBConfig{
			URL: getEnv("APP_DB_URL", "postgres://agent:agent@localhost:5433/service_desk?sslmode=disable"),
		},
		Langfuse: LangfuseConfig{
			Host:           getEnv("LANGFUSE_HOST", "http://localhost:3000"),
			PublicKey:      os.Getenv("LANGFUSE_PUBLIC_KEY"),
			SecretKey:      os.Getenv("LANGFUSE_SECRET_KEY"),
			Release:        getEnv("APP_RELEASE", "dev"),
			PromptLabel:    getEnv("LANGFUSE_PROMPT_LABEL", "production"),
			PromptCacheTTL: 30 * time.Second,
		},
	}

	if v := os.Getenv("LANGFUSE_PROMPT_CACHE_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("LANGFUSE_PROMPT_CACHE_TTL: %w", err)
		}
		cfg.Langfuse.PromptCacheTTL = d
	}

	if v := os.Getenv("LLM_TEMPERATURE"); v != "" {
		t, err := strconv.ParseFloat(v, 32)
		if err != nil {
			return Config{}, fmt.Errorf("LLM_TEMPERATURE: %w", err)
		}
		cfg.LLM.Temperature = float32(t)
	}

	return cfg, cfg.validate()
}

func (c Config) validate() error {
	var missing []string
	if c.Langfuse.PublicKey == "" {
		missing = append(missing, "LANGFUSE_PUBLIC_KEY")
	}
	if c.Langfuse.SecretKey == "" {
		missing = append(missing, "LANGFUSE_SECRET_KEY")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}
	return nil
}

// lookupEnv, в отличие от getEnv, позволяет задать пустое значение.
func lookupEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
