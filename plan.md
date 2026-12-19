# План демо-проекта: Service Desk Agent (Go + Eino + Langfuse)

## Идея

AI-агент первой линии техподдержки на Go. Проект демонстрирует RAG, вызов инструментов,
многошаговые диалоги и оценку качества. Главная цель — наглядно показать возможности
Langfuse на реалистичном сценарии и то, что Langfuse не привязан к Python.

## Функциональность агента

1. Отвечает на вопросы по базе знаний (RAG по FAQ и инструкциям в markdown).
2. Классифицирует обращение: категория, приоритет, тональность.
3. Вызывает инструменты:
   - `search_kb` — поиск по базе знаний;
   - `get_ticket_status` — статус тикета из базы приложения (PostgreSQL);
   - `create_ticket` — создание тикета, если ответа в базе нет;
   - `add_ticket_comment` — дополнение существующей заявки (добавлен на этапе 5: без него модель
     «обновляла» заявку на словах, не вызывая инструментов);
   - `escalate_to_human` — передача человеку, если клиент зол или вопрос сложный.
4. Ведет диалог с памятью в рамках сессии.

## Что показываем в Langfuse и как

| Возможность Langfuse | Что на ней показать | Как реализуем в Go |
|---|---|---|
| Tracing | Полное дерево вызовов: классификация, retrieval, tool calls, финальный ответ | Callback handler `eino-ext/callbacks/langfuse` |
| Sessions / Users | Многошаговые диалоги, сгруппированные по `session_id` и `user_id` | `langfuse.SetTrace(ctx, WithSessionID(...), WithUserID(...))` |
| Prompt Management | Системный промпт и промпт классификатора хранятся в Langfuse с версиями, а не в коде | REST API (`GET/POST /api/public/v2/prompts`) через свой клиент `observability.LangfuseAPI` + кэш `internal/prompts` |
| Cost / latency | Сравнение стоимости и задержки разных моделей | Из трейсов, при условии что handler передает usage модели |
| User feedback | Кнопки 👍/👎 в UI отправляют score в трейс | Scores API (через SDK или REST) |
| LLM-as-a-judge | Автоматическая оценка ответов: релевантность и опора на базу знаний | Настраивается в UI Langfuse, от языка приложения не зависит |
| Datasets + Experiments | Набор из 20–30 эталонных вопросов, прогон двух версий промпта и сравнение метрик | Свой раннер на Go: `Datasets()` + dataset run items из `git-hulk/langfuse-go` |

## Стек

- Go
- Eino (CloudWeGo) — компоненты, граф, агент с инструментами
- eino-ext — провайдер модели, embedder, callback для Langfuse
- Модель — локальная `google/gemma-3-12b` в LM Studio (OpenAI-совместимый сервер `http://127.0.0.1:1234/v1`),
  температура 0.2. Сначала была `deepseek/deepseek-r1-0528-qwen3-8b`, но на первом же сценарии агента
  она проигнорировала найденную статью, выдумала факт и тратила по 10–17 с на рассуждения; gemma на том же
  сценарии ответила по статье за 23 с на весь ход. Компонент `eino-ext/components/model/deepseek`
  (работает с любым OpenAI-совместимым API) + обертка, переносящая `<think>...</think>` в `ReasoningContent`.
  Провайдер меняется через `LLM_BASE_URL` / `LLM_API_KEY` / `LLM_MODEL` / `LLM_TEMPERATURE`.
  OpenCode Go для чат-модели не используем: по правилам подписка только для coding-агентов
  (embedding-модели Go разрешены для любых клиентов)
- Embeddings — локальная `text-embedding-multilingual-e5-base` в LM Studio (768 измерений, префиксы
  `passage: ` / `query: `; сборка сообщества `dinab/multilingual-e5-base-Q8_0-GGUF`). Сравнивали с
  `nomic-embed-text-v1.5` на 12 размеченных русских запросах: top-1 у обеих 10/12, но e5 заметно лучше
  отделяет нерелевантные запросы и понимает «впн» = VPN. Запасной вариант — embedding-модели OpenCode Go
- База приложения — PostgreSQL 17 + pgvector (отдельный контейнер `app-db`): и векторы базы знаний, и тикеты.
  Готовых компонентов для pgvector в eino-ext нет, поэтому Indexer и Retriever пишем сами
  по интерфейсам Eino (`Store` / `Retrieve`). Схему создает приложение своими миграциями
- Интерфейс — HTTP-сервер на Go + HTMX (простой чат)
- `git-hulk/langfuse-go` — промпты, датасеты, scores
- Langfuse — self-hosted через Docker Compose или облако
- Docker Compose — Langfuse + PostgreSQL/pgvector для локального запуска

## Сценарий демо (5–10 минут)

1. Пользователь задает вопрос → агент находит ответ в базе знаний → в Langfuse виден трейс с retrieval.
2. Вопрос не из базы → агент создает тикет → в трейсе виден вызов инструмента.
3. Злой клиент → эскалация человеку.
4. Ставим 👎 → оценка появляется в Langfuse.
5. Меняем промпт в Langfuse UI без деплоя → поведение агента меняется.
6. Прогоняем dataset на версиях v1 и v2 промпта и сравниваем scores (самый сильный момент демо).

## Этапы реализации

1. ✅ **Каркас проекта:** `go mod init`, структура пакетов, `.env.example`, Docker Compose с Langfuse и PostgreSQL/pgvector.
2. **Трейсинг с первого дня:** подключить Langfuse handler из eino-ext как глобальный callback,
   не забыть вызвать `flusher()` при завершении. Код уже есть (`internal/observability`, `cmd/smoke`),
   осталось прогнать `make smoke` с ключом OpenCode Go и проверить трейс в UI.
3. ✅ **База знаний и RAG:** 8 статей в `kb/` (29 фрагментов по разделам `##`), `cmd/kb index|search|tool`,
   свой `kb.Store` (Indexer + Retriever Eino) на pgvector: таблица `kb_chunks` с `vector(768)` и HNSW-индексом
   по косинусному расстоянию, миграции встроены в бинарник (`internal/db`). Пересчет векторов только для
   измененных фрагментов (хеш модели, префикса и текста), удаление устаревших. Инструмент `search_kb`
   с порогом релевантности `kb.DefaultMinScore = 0.80`. В Langfuse поиск виден как retriever → embedding.
4. ✅ **Тикеты:** таблицы `tickets` и `ticket_events` (миграция 0002), демо-заявки TCK-1001…1004 (миграция 0003,
   новые начинаются с TCK-1101), пакет `internal/tickets` (Repo + инструменты `get_ticket_status`, `create_ticket`,
   `escalate_to_human`), `cmd/tickets` и `cmd/migrate`. Пользователь берется из `internal/session` (context),
   а не из аргументов модели: агент не видит и не меняет чужие заявки, чужой номер отвечает «не найдена».
   Эскалация решенной заявки переоткрывает ее; эскалация инцидента безопасности — всегда critical.
5. ✅ **Агент:** `internal/agent` — классификатор (граф Eino: модель `classifier` → `parse_classification`,
   JSON: intent / category / priority / sentiment) + ADK `ChatModelAgent` с 5 инструментами, системный промпт
   с датой и подсказками по классификации, память `internal/memory` (последние 20 сообщений, TTL 2 ч, в памяти
   процесса). Сборка зависимостей — `internal/app`, консольный чат — `cmd/chat`. В Langfuse трейс
   `support-chat` → `classify` + `support_agent` → вызовы модели и инструментов (служебные узлы ADK схлопнуты).
   Защита от дублей в коде: повторный `create_ticket` в том же диалоге дописывает комментарий в открытую
   заявку, `escalate_to_human` без номера эскалирует открытую заявку диалога.
   Для `reason=angry_user` код понижает critical до high: модель упорно ставила critical поломке у одного
   сотрудника, хотя промпт это запрещает.
6. ✅ **Интерфейс:** `internal/web` + `cmd/server` — чат на HTMX (htmx 2.0.11 в репозитории, сверен с хешем npm),
   выбор демо-пользователя и новый диалог (cookies), `userId` / `sessionId` в трейсе, ссылки на трейс и сессию
   в Langfuse. 👍/👎 → score `user_feedback` (BOOLEAN, с комментарием), классификация → категориальные scores
   `intent` / `category` / `priority` / `sentiment`. Источники ответа берутся из результатов `search_kb`
   (gemma не ставит ссылки в тексте, хотя промпт просит), статьи открываются по `/kb/<файл>.md`.
   Scores пишем своим REST-клиентом (`observability.LangfuseAPI`), без SDK.
7. ✅ **Prompt Management:** промпты `support-agent-system` и `support-agent-classifier` (text, переменные
   `{{now}}`, `{{classification}}`) живут в Langfuse; `make prompts` создает недостающие из кода,
   `cmd/prompts list | show | push` — просмотр и новые версии. `internal/prompts.Store` берет версию по метке
   `LANGFUSE_PROMPT_LABEL` (по умолчанию production) с кэшем `LANGFUSE_PROMPT_CACHE_TTL` (30 с) и не падает:
   при недоступном Langfuse — последняя полученная версия, если ее нет — текст из кода (версия 0).
   Генерации связаны с версией промпта (в Langfuse видны `promptName` / `promptVersion`): обработчик
   eino-ext этого не умеет, поэтому свой callback-обработчик дописывает атрибуты
   `langfuse.observation.prompt.*` в span генерации. В веб-чате под ответом видны версии промптов.
   Проверено вживую: новая версия с меткой staging дошла до работающего сервера за 30 с без перезапуска.
   Вместо `git-hulk/langfuse-go` — свой REST-клиент: он уже был для scores, а для промптов хватило
   трех вызовов, лишняя зависимость не нужна.
8. **Оценки:** датасет эталонных вопросов, LLM-as-a-judge в Langfuse, CLI-раннер эксперимента для сравнения версий промпта.
9. **Подготовка демо:** README с инструкцией запуска и сценарием показа.

## Открытые вопросы (проверить на первых этапах)

Выяснено:
- ⚠️ Langfuse v4 (self-hosted 4.101.0) не принимает старый ingestion API, через который пишет
  `eino-ext/callbacks/langfuse` (v1). Используем `eino-ext/callbacks/langfuse/v2`: он шлет трейсы через
  OpenTelemetry (`/api/public/otel/v1/traces`). Проверено: трейс, сессия, пользователь и модель видны в Langfuse.
- ✅ Trace ID задаем сами: `handler.StartTrace(ctx, langfuse.WithID(id))`, формат — 32 hex-символа (OTel).
  Так привяжем трейс к score от 👍/👎 и к dataset run item.
- ✅ Handler передает имя модели, параметры и usage.
- В Langfuse v4 трейсы читаются через `GET /api/public/v2/observations?traceId=...`; старый
  `GET /api/public/traces/{id}` отключен.

Осталось проверить:
- Считает ли Langfuse стоимость для `deepseek-v4.1-flash`: скорее всего, понадобится своя model definition
  с ценами в настройках Langfuse.
- Для сравнения версий промпта на этапе 8: новую версию публиковать с меткой (например `staging`) и запускать
  прогон с `LANGFUSE_PROMPT_LABEL=staging`; production при этом не меняется.
- Eino вызывает OnStart обработчиков с конца списка: обработчик связи с промптом регистрируется перед
  обработчиком Langfuse (тест `TestPromptLinkedToGeneration` падает при обратном порядке).
- Порог `kb.DefaultMinScore = 0.80` подобран на 14 запросах: перепроверить на датасете (этап 8).
- Сроки реакции и решения продублированы в `internal/tickets/tools.go` из `kb/support-sla.md`:
  при изменении статьи обновлять оба места.
- Возможный инструмент `list_my_tickets` («какие у меня открытые заявки?») — репозиторий уже умеет `ListByUser`.
- Возможное улучшение поиска: гибрид с полнотекстовым поиском Postgres (tsvector, русская морфология) через RRF.
- В Langfuse у embedding-наблюдений в output пишется весь вектор (768 чисел) — шумно. Можно урезать
  через `MaskFunc` / `MaxAttributeValueLength` в настройках handler.
- Агент (gemma-3-12b) при инциденте безопасности не всегда сам вызывает `escalate_to_human`: иногда дает
  шаги и предлагает передать специалисту. Варианты: guardrail в коде по классификации или более сильная модель.
  Хороший кейс для датасета на этапе 8.
- Время ответа 12–25 с на ход (классификатор + 2 вызова модели). Можно ускорить: классификатор на меньшей
  модели или классификация параллельно с первым шагом агента.
- Langfuse перезаписывает score, только если совпадают `id`, `name` и дата `timestamp`; иначе создается второй.
  Поэтому у `user_feedback` стабильный ID (`<traceId>-user_feedback`) и время ответа в качестве timestamp.
  Прочитать scores через API в режиме v4 events_only нельзя (проверяли через ClickHouse).
- `lms` (CLI LM Studio) с заданным `http_proxy` не находит приложение — в Makefile прокси для него снят.
- Стоимость в Langfuse: локальная модель бесплатна. Чтобы показать cost tracking на демо, можно завести
  в Langfuse model definition с условной ценой.
- В потоковом режиме LM Studio не присылает usage: проверить `stream_options.include_usage`.
- Свободного места на диске около 16 ГБ: модели крупнее 8B ставить с осторожностью.

## Принципы

- Трейсинг подключаем сразу, остальные функции Langfuse — по мере развития.
- Датасет с эталонными ответами важнее красивого интерфейса: без него не показать сравнение версий.
- Перед написанием кода сверяемся с актуальной документацией Eino, eino-ext и Langfuse.
