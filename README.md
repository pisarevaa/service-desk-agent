# service-desk-agent

Демо AI-агента первой линии техподдержки на Go: Eino + локальная LLM (LM Studio) + Langfuse + PostgreSQL/pgvector.
План проекта — в [plan.md](plan.md).

## Требования

- Go 1.26+
- Docker с Docker Compose
- LM Studio с моделями `google/gemma-3-12b` (около 8 ГБ) и `text-embedding-multilingual-e5-base`
  (около 300 МБ, скачать: `~/.lmstudio/bin/lms get multilingual-e5-base --gguf -y`)

## Быстрый старт

```bash
cp .env.example .env
make up                     # Langfuse + PostgreSQL/pgvector; первый запуск качает образы и идет несколько минут
make llm                    # запустить сервер LM Studio и загрузить чат- и embedding-модели
make migrate                # создать таблицы и демо-заявки (TCK-1001…1004)
make prompts                # создать промпты агента и судьи в Langfuse из кода (существующие не трогает)
make kb-index               # загрузить статьи kb/*.md в pgvector (повторный запуск пересчитывает только изменения)
make smoke                  # один запрос к модели, трейс уходит в Langfuse (go run ./cmd/smoke -stream — потоком)
go run ./cmd/chat           # консольный чат с агентом (go run ./cmd/chat -m "..." -m "..." — сценарий)
make run                    # веб-чат: http://localhost:8088
```

## Сценарий демо (10 минут)

Что показываем: агент на Go (Eino) с локальной моделью отвечает по базе знаний, создает и эскалирует
заявки, а Langfuse показывает, что происходило внутри, собирает оценки пользователей, хранит промпты
и сравнивает версии промптов на эталонном датасете.

### Подготовка (за 15 минут до показа)

```bash
make up && make llm          # окружение и модели; первый ответ после загрузки модели медленнее
make run                     # веб-чат: http://localhost:8088
go run ./cmd/prompts list    # support-agent-system: production на v1, staging на новой версии
```

- Заранее прогнать оба эксперимента для шага 6 (около 4 минут каждый, по 25 обращений):
  `make eval NAME="v1 production"` и `make eval LABEL=staging NAME="v3 staging"`.
- Открыть вкладки: веб-чат, Langfuse → Tracing, Langfuse → Prompts → `support-agent-system`,
  Langfuse → Datasets → `support-agent-eval`.
- Прогнать фразы сценария один раз: модель локальная (12B), ответы занимают 7–13 секунд и иногда
  отличаются от прогона к прогону.

### Шаги

1. **Ответ по базе знаний.** В чате: «Забыл пароль от учетной записи, как его сбросить?»
   Агент вызывает `search_kb` и отвечает шагами из `password-reset.md`; под ответом — источник,
   классификация и вызовы инструментов. По ссылке «Открыть трейс в Langfuse»: генерация классификатора,
   вызов `search_kb` с найденными фрагментами и их релевантностью, генерация ответа, привязанная
   к версии промпта, токены и время.
2. **Заявка с памятью диалога.** «Не работает веб-камера на ноутбуке» — агент предлагает шаги из базы.
   Затем «Перезагрузка не помогла, создайте заявку» — агент вызывает `create_ticket` и называет номер
   TCK-… и сроки. На странице сессии в Langfuse (ссылка в шапке чата) обе реплики собраны в один диалог.
   Если попросить заявку одной репликой сразу, модель иногда только ищет в базе и заявку не создает,
   поэтому в демо — два шага.
3. **Раздраженный пользователь → человек.** «Уже третий раз пишу! Ноутбук опять не включается,
   вы вообще работаете?!» — классификатор ставит `sentiment=angry`, агент вызывает `escalate_to_human`.
   В трейсе видно, что модель попросила приоритет `critical`, а инструмент понизил его до `high`:
   раздражение приоритет не повышает (правило в коде, а не только в промпте).
4. **Оценка пользователя.** Под ответом нажать 👎 и написать комментарий. В трейсе появляется score
   `user_feedback` = 0 с комментарием; в Tracing трейсы можно отфильтровать по этому score
   и по категориальным `intent`, `category`, `priority`, `sentiment`.
5. **Промпт меняется без деплоя.** В Langfuse → Prompts → `support-agent-system` создать новую версию,
   добавив правило
   `8. В конце каждого ответа добавляй отдельной строкой: «Если ответ не помог — нажмите 👎 и напишите, что не так.»`
   и поставить на нее метку `production`. Через 30 секунд (кэш промпта) задать в чате любой вопрос:
   в ответе новая строка, под ответом — «промпт vN», в трейсе генерация связана с новой версией.
   Откат — вернуть метку на v1 в интерфейсе или командой
   `go run ./cmd/prompts label support-agent-system 1 production`.
6. **Сравнение версий промпта на датасете.** Langfuse → Datasets → `support-agent-eval` → эксперименты
   `v1 production` и `v3 staging`: по каждому из 25 обращений трейс и scores (`tools_ok`, `checks_ok`,
   `judge_correctness` и другие). В терминале — сравнение отчетов (пути к ним печатает прогон):
   `go run ./cmd/eval compare eval/results/v1_production.json eval/results/v3_staging.json`.
   История, которую стоит рассказать: промежуточная версия v2 подняла точность классификатора, но перестала
   эскалировать фишинг и потерю ноутбука (`tools_ok` 100% → 88%). Без датасета эта регрессия ушла бы
   в production. Вживую можно прогнать только группу: `make eval LABEL=staging ONLY=escalation NAME="..."`
   (4 обращения, 1–2 минуты).

После показа: вернуть `production` на v1 (команда из шага 5), если ее переносили.

## Веб-чат

- В шапке выбирается демо-пользователь (`demo-user` — заявки TCK-1001…1003, `other-user` — TCK-1004)
  и начинается новый диалог. Пользователь и сессия хранятся в cookies и попадают в трейс
  (`userId`, `sessionId`): в Langfuse все сообщения диалога видны на странице сессии, ссылка — в шапке.
- Под ответом: источники из базы знаний (ссылки на `/kb/<статья>.md`), а в раскрывающемся блоке —
  классификация, вызовы инструментов с результатами, время ответа и ссылка на трейс.
- 👍/👎 отправляют в Langfuse score `user_feedback` (BOOLEAN), после 👎 можно добавить комментарий.
  Повторная оценка перезаписывает прежнюю: у score стабильные ID, имя и время.
- Классификация обращения уходит в Langfuse категориальными scores `intent`, `category`, `priority`,
  `sentiment` — по ним можно фильтровать трейсы.

Langfuse: http://localhost:3000, вход — `admin@example.com` / `changeme-local`.
Организация, проект `service-desk-agent` и API-ключи создаются автоматически
из переменных `LANGFUSE_INIT_*` в `.env` при первом запуске.

## Промпты в Langfuse

Системный промпт агента (`support-agent-system`) и промпт классификатора (`support-agent-classifier`)
хранятся в Langfuse Prompt Management (Prompts в интерфейсе). Агент берет версию с меткой
`LANGFUSE_PROMPT_LABEL` (по умолчанию `production`) и кэширует ее на `LANGFUSE_PROMPT_CACHE_TTL` (30 с):
новая версия с этой меткой доходит до работающего сервера без перезапуска. Генерации в трейсах связаны
с версией промпта, в веб-чате она видна под ответом.

```bash
go run ./cmd/prompts list                                   # промпты, версии, метки
go run ./cmd/prompts show support-agent-system              # текст версии production (-label staging)
go run ./cmd/prompts push support-agent-system -file new.txt -label staging -m "Что поменял"
go run ./cmd/prompts label support-agent-system 3 production  # выпуск версии 3 (откат — та же команда с 1)
HTTP_ADDR=:8089 LANGFUSE_PROMPT_LABEL=staging make run      # второй сервер на версии staging
```

Если Langfuse недоступен или промпта нет, агент работает на последней полученной версии,
а если ее нет — на тексте из `internal/agent/prompts.go`.

## Оценка: датасет и эксперименты

`eval/dataset.json` — 25 эталонных обращений (база знаний, заявки, эскалация, вопросы не по теме,
вопрос без ответа в базе) с ожидаемым поведением: какие инструменты вызвать и какие нельзя, какие статьи
должен найти поиск, какие факты должны быть в ответе, и эталон для LLM-судьи.

```bash
go run ./cmd/eval push                                 # загрузить датасет в Langfuse (Datasets)
make eval                                              # прогон на промптах production
make eval LABEL=staging NAME="v2 staging"              # прогон на версии промптов с меткой staging
make eval ONLY=escalation                              # только группа или ID с подстрокой
go run ./cmd/eval compare eval/results/A.json eval/results/B.json
```

Прогон идет во временной базе (свежие демо-заявки + копия базы знаний из рабочей), поэтому заявки,
которые создает агент, не попадают в рабочие данные. Каждый элемент — трейс в environment `experiment`,
привязанный к эксперименту и элементу датасета (OTel-атрибуты `langfuse.experiment.*`; старый API
dataset-run-items в Langfuse v4 устарел). На корневое наблюдение трейса пишутся scores:

| Score | Что проверяет |
|---|---|
| `tools_ok` | нужные инструменты вызваны, запрещенные — нет |
| `intent_ok` | классификатор определил намерение (и тон, если задан) |
| `retrieval_ok` | `search_kb` вернул нужные статьи |
| `facts_ok` | в ответе есть обязательные факты и нет запрещенных |
| `checks_ok` | все детерминированные проверки пройдены |
| `judge_correctness` | LLM-судья: 1 — correct, 0.5 — partial, 0 — incorrect (с объяснением в комментарии) |
| `latency_seconds` | время ответа на последнюю реплику |

Промпт судьи (`support-agent-judge`) тоже в Langfuse и всегда берется с меткой `production`, чтобы
сравниваемые прогоны оценивал один и тот же судья. Его трейсы — `eval-judge` в том же environment.
В Langfuse: Datasets → `support-agent-eval` → эксперименты, сравнение прогонов по scores.
Отчеты прогонов сохраняются в `eval/results/` (не в git).

## Сервисы Docker Compose

| Сервис | Порт на хосте | Назначение |
|---|---|---|
| langfuse-web | 3000 | UI и API Langfuse |
| langfuse-worker | 127.0.0.1:3030 | Фоновая обработка событий |
| langfuse-ai-gateway | 3031 | AI gateway Langfuse (без ключей не настроен, не используется) |
| postgres, clickhouse, redis, minio | 5432, 8123/9000, 6379, 9090/9091 | Хранилища Langfuse |
| app-db | 127.0.0.1:5433 | PostgreSQL 17 + pgvector: база знаний с векторами (RAG) и тикеты. Подключение: `APP_DB_URL` |

`make down` останавливает окружение, данные остаются в Docker volumes.
Полная очистка: `docker compose down -v`.

## Структура

```
cmd/server         веб-чат с агентом (HTMX)
cmd/chat           консольный чат с агентом
cmd/smoke          проверка связки модель → Langfuse
cmd/kb             индексация базы знаний и поиск: kb index | kb search "..." | kb tool "..."
cmd/tickets        заявки и вызов инструментов как у агента: tickets [-user u] list | tool <name> '<json>'
cmd/migrate        применение миграций
cmd/prompts        промпты в Langfuse: list | seed | show | push | label
cmd/eval           оценка: push (датасет в Langfuse) | run (эксперимент) | compare (два отчета)
eval/dataset.json  эталонные обращения для оценки
kb/                статьи базы знаний (markdown)
internal/config    загрузка настроек из .env и окружения
internal/db        пул соединений PostgreSQL + миграции (internal/db/migrations)
internal/kb        загрузка статей, хранилище pgvector (Indexer + Retriever), инструмент search_kb
internal/agent     агент: классификатор, ADK ChatModelAgent с инструментами, промпты
internal/app       сборка зависимостей (Langfuse, база, модели, инструменты, агент)
internal/memory    история диалога в рамках сессии
internal/prompts   промпты из Langfuse: кэш, запасной текст из кода, подстановка переменных
internal/eval      датасет, детерминированные проверки, LLM-судья, раннер эксперимента, отчет
internal/tickets   заявки: хранилище и инструменты get_ticket_status, create_ticket, add_ticket_comment, escalate_to_human
internal/session   пользователь и диалог в context (инструменты не доверяют ID от модели)
internal/dbtest    временные базы для интеграционных тестов
internal/llm       chat-модель (с отделением <think>) и embedding-модель
internal/observability  Langfuse: callback handler для Eino (OpenTelemetry), связь генераций с промптом, REST-клиент (scores, промпты)
internal/web       веб-чат: обработчики, шаблоны, статика (htmx 2.0.11 лежит в репозитории)
```

Тесты: `make test`. Интеграционные тесты создают временные базы в app-db, поэтому нужен `make up`;
без базы они пропускаются.
