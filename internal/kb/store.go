package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/components/indexer"
	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/schema"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"
)

// Dimensions — размерность вектора в таблице kb_chunks (см. миграцию 0001).
const Dimensions = 768

const defaultTopK = 4

// Store хранит фрагменты базы знаний в PostgreSQL/pgvector.
// Реализует интерфейсы Eino indexer.Indexer и retriever.Retriever,
// поэтому его можно ставить узлом в граф или вызывать из инструмента.
//
// Сам отправляет callbacks Eino: в Langfuse поиск виден как observation
// типа retriever, а вызов embedding-модели — как дочерний.
type Store struct {
	pool *pgxpool.Pool
	emb  embedding.Embedder
	cfg  StoreConfig
}

// StoreConfig — параметры embedding-модели, от которых зависят векторы.
type StoreConfig struct {
	// Model входит в хеш фрагмента: при смене модели векторы пересчитаются.
	Model string
	// Префиксы добавляются к тексту перед расчетом вектора (см. config.EmbeddingConfig).
	DocPrefix   string
	QueryPrefix string
}

var (
	_ indexer.Indexer     = (*Store)(nil)
	_ retriever.Retriever = (*Store)(nil)
)

// NewStore создает хранилище.
func NewStore(pool *pgxpool.Pool, emb embedding.Embedder, cfg StoreConfig) *Store {
	return &Store{pool: pool, emb: emb, cfg: cfg}
}

func (s *Store) GetType() string          { return "PGVector" }
func (s *Store) IsCallbacksEnabled() bool { return true }

// Store сохраняет фрагменты. Вектор пересчитывается только для новых
// и изменившихся фрагментов: хеш учитывает текст, модель и префикс.
func (s *Store) Store(ctx context.Context, docs []*schema.Document, _ ...indexer.Option) (ids []string, err error) {
	ctx = callbacks.EnsureRunInfo(ctx, s.GetType(), components.ComponentOfIndexer)
	ctx = callbacks.OnStart(ctx, &indexer.CallbackInput{Docs: docs})
	defer func() {
		if err != nil {
			callbacks.OnError(ctx, err)
			return
		}
		callbacks.OnEnd(ctx, &indexer.CallbackOutput{IDs: ids})
	}()

	if len(docs) == 0 {
		return nil, nil
	}

	ids = make([]string, len(docs))
	hashes := make([]string, len(docs))
	for i, d := range docs {
		if d.ID == "" {
			return nil, fmt.Errorf("document %d has empty ID", i)
		}
		ids[i] = d.ID
		hashes[i] = contentHash(s.cfg.Model + "\x00" + s.cfg.DocPrefix + s.embeddingText(d))
	}

	existing, err := s.existingHashes(ctx, ids)
	if err != nil {
		return nil, err
	}

	var toEmbed []int
	for i := range docs {
		if existing[ids[i]] != hashes[i] {
			toEmbed = append(toEmbed, i)
		}
	}
	if len(toEmbed) == 0 {
		return ids, nil
	}

	texts := make([]string, len(toEmbed))
	for j, i := range toEmbed {
		texts[j] = s.cfg.DocPrefix + s.embeddingText(docs[i])
	}
	vectors, err := s.emb.EmbedStrings(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("embed documents: %w", err)
	}
	if len(vectors) != len(texts) {
		return nil, fmt.Errorf("embedder returned %d vectors for %d texts", len(vectors), len(texts))
	}

	batch := &pgx.Batch{}
	for j, i := range toEmbed {
		vec, err := toVector(vectors[j])
		if err != nil {
			return nil, fmt.Errorf("document %s: %w", ids[i], err)
		}
		d := docs[i]
		batch.Queue(`
			INSERT INTO kb_chunks (id, source, title, section, content, content_hash, embedding, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			ON CONFLICT (id) DO UPDATE SET
				source = EXCLUDED.source, title = EXCLUDED.title, section = EXCLUDED.section,
				content = EXCLUDED.content, content_hash = EXCLUDED.content_hash,
				embedding = EXCLUDED.embedding, updated_at = now()`,
			d.ID, MetaString(d, MetaSource), MetaString(d, MetaTitle), MetaString(d, MetaSection),
			d.Content, hashes[i], vec)
	}
	if err := s.pool.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("upsert chunks: %w", err)
	}
	return ids, nil
}

// Prune удаляет фрагменты, которых нет в keepIDs (удаленные статьи и разделы).
func (s *Store) Prune(ctx context.Context, keepIDs []string) (int64, error) {
	tag, err := s.pool.Exec(ctx, "DELETE FROM kb_chunks WHERE NOT (id = ANY($1))", keepIDs)
	if err != nil {
		return 0, fmt.Errorf("prune chunks: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Retrieve ищет фрагменты, ближайшие к запросу по косинусному расстоянию.
// Score = 1 - расстояние (1 — совпадение по смыслу, около 0 — не связано).
// Поддерживает опции retriever.WithTopK и retriever.WithScoreThreshold.
func (s *Store) Retrieve(ctx context.Context, query string, opts ...retriever.Option) (docs []*schema.Document, err error) {
	o := retriever.GetCommonOptions(&retriever.Options{TopK: ptr(defaultTopK)}, opts...)
	topK := defaultTopK
	if o.TopK != nil && *o.TopK > 0 {
		topK = *o.TopK
	}

	ctx = callbacks.EnsureRunInfo(ctx, s.GetType(), components.ComponentOfRetriever)
	ctx = callbacks.OnStart(ctx, &retriever.CallbackInput{
		Query:          query,
		TopK:           topK,
		ScoreThreshold: o.ScoreThreshold,
	})
	defer func() {
		if err != nil {
			callbacks.OnError(ctx, err)
			return
		}
		callbacks.OnEnd(ctx, &retriever.CallbackOutput{Docs: docs})
	}()

	vectors, err := s.emb.EmbedStrings(ctx, []string{s.cfg.QueryPrefix + query})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	if len(vectors) != 1 {
		return nil, fmt.Errorf("embedder returned %d vectors for 1 query", len(vectors))
	}
	vec, err := toVector(vectors[0])
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, source, title, section, content, 1 - (embedding <=> $1) AS score
		FROM kb_chunks
		ORDER BY embedding <=> $1
		LIMIT $2`, vec, topK)
	if err != nil {
		return nil, fmt.Errorf("search chunks: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id, source, title, section, content string
		var score float64
		if err := rows.Scan(&id, &source, &title, &section, &content, &score); err != nil {
			return nil, fmt.Errorf("scan chunk: %w", err)
		}
		if o.ScoreThreshold != nil && score < *o.ScoreThreshold {
			continue
		}
		doc := &schema.Document{
			ID:      id,
			Content: content,
			MetaData: map[string]any{
				MetaSource:  source,
				MetaTitle:   title,
				MetaSection: section,
			},
		}
		docs = append(docs, doc.WithScore(score))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search chunks: %w", err)
	}
	return docs, nil
}

func (s *Store) existingHashes(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT id, content_hash FROM kb_chunks WHERE id = ANY($1)", ids)
	if err != nil {
		return nil, fmt.Errorf("load chunk hashes: %w", err)
	}
	defer rows.Close()

	hashes := make(map[string]string, len(ids))
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, fmt.Errorf("scan chunk hash: %w", err)
		}
		hashes[id] = hash
	}
	return hashes, rows.Err()
}

// embeddingText — текст, по которому считается вектор: заголовки статьи
// и раздела дают модели контекст, которого нет в самом фрагменте.
func (s *Store) embeddingText(d *schema.Document) string {
	text := d.Content
	if title := MetaString(d, MetaTitle); title != "" {
		text = title + "\n" + text
	}
	return text
}

func contentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func toVector(v []float64) (pgvector.Vector, error) {
	if len(v) != Dimensions {
		return pgvector.Vector{}, fmt.Errorf(
			"embedding has %d dimensions, table expects %d: change the model or add a migration", len(v), Dimensions)
	}
	f := make([]float32, len(v))
	for i, x := range v {
		f[i] = float32(x)
	}
	return pgvector.NewVector(f), nil
}

func ptr[T any](v T) *T { return &v }
