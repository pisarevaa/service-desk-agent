-- База знаний: фрагменты статей с векторами для семантического поиска.
-- Размерность 768: ее дают и multilingual-e5-base, и nomic-embed-text-v1.5.
-- При смене embedding-модели с другой размерностью нужна новая миграция и переиндексация.
CREATE TABLE kb_chunks (
    id           text PRIMARY KEY,           -- "<source>#<номер фрагмента>"
    source       text NOT NULL,              -- путь к статье относительно каталога kb
    title        text NOT NULL DEFAULT '',   -- заголовок статьи (# ...)
    section      text NOT NULL DEFAULT '',   -- заголовок раздела (## ...)
    content      text NOT NULL,
    content_hash text NOT NULL,              -- sha256 модели, префикса и текста: не пересчитываем вектор без изменений
    embedding    vector(768) NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX kb_chunks_source_idx ON kb_chunks (source);

-- HNSW-индекс по косинусному расстоянию (оператор <=>).
CREATE INDEX kb_chunks_embedding_idx ON kb_chunks USING hnsw (embedding vector_cosine_ops);
