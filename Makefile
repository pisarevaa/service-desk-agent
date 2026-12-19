.PHONY: up down logs ps llm migrate prompts eval kb-index run smoke build test vet tidy

# lms общается с приложением LM Studio по localhost, а с заданным http_proxy не находит его.
LMS ?= env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY -u all_proxy -u ALL_PROXY $(HOME)/.lmstudio/bin/lms
LLM_MODEL_KEY ?= google/gemma-3-12b
EMBED_MODEL_KEY ?= text-embedding-multilingual-e5-base

up: ## Поднять Langfuse и PostgreSQL/pgvector
	docker compose up -d

down: ## Остановить окружение (данные сохраняются)
	docker compose down

logs:
	docker compose logs -f langfuse-web langfuse-worker

ps:
	docker compose ps

llm: ## Запустить сервер LM Studio и загрузить чат- и embedding-модели
	$(LMS) server start
	$(LMS) ps 2>/dev/null | grep -q '$(LLM_MODEL_KEY)' || $(LMS) load $(LLM_MODEL_KEY) --context-length 16384 -y
	$(LMS) ps 2>/dev/null | grep -q '$(EMBED_MODEL_KEY)' || $(LMS) load $(EMBED_MODEL_KEY) -y

migrate: ## Применить миграции к базе приложения
	go run ./cmd/migrate

prompts: ## Создать промпты агента в Langfuse из кода (существующие не трогает)
	go run ./cmd/prompts seed

eval: ## Прогнать датасет eval/dataset.json как эксперимент Langfuse (LABEL=staging NAME="..." ONLY=группа)
	go run ./cmd/eval run $(if $(LABEL),-label $(LABEL)) $(if $(NAME),-name "$(NAME)") $(if $(ONLY),-only $(ONLY))

kb-index: ## Проиндексировать базу знаний kb/*.md в pgvector
	go run ./cmd/kb index

run: ## Запустить HTTP-сервер агента
	go run ./cmd/server

smoke: ## Один запрос к модели с трейсом в Langfuse
	go run ./cmd/smoke

build:
	go build -o bin/ ./cmd/...

test:
	go test ./...

vet:
	go vet ./...

tidy:
	go mod tidy
