SHELL := /bin/sh

DATABASE_URL   ?= postgres://tally:tally@localhost:5432/tally?sslmode=disable
REDIS_URL      ?= redis://localhost:6379/0
WEBHOOK_SECRET ?= local-development-secret
MIGRATIONS_DIR ?= ./migrations

.DEFAULT_GOAL := help
.PHONY: help up down reset migrate api test lint check seed images

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

up: ## Start postgres and redis
	docker compose up -d postgres redis

down: ## Stop the local dependencies
	docker compose down

reset: ## Drop the local volumes and start from an empty database
	docker compose down -v
	docker compose up -d postgres redis

migrate: ## Apply pending migrations
	go run ./cmd/migrate up --dir $(MIGRATIONS_DIR) --database-url "$(DATABASE_URL)"

api: ## Run the API on the host
	DATABASE_URL="$(DATABASE_URL)" \
	REDIS_URL="$(REDIS_URL)" \
	WEBHOOK_SECRET="$(WEBHOOK_SECRET)" \
	go run ./cmd/api

test: ## Run the test suite
	go test ./...

lint: ## Run go vet
	go vet ./...

check: ## Static checks for the migrations
	python3 tools/check_migrations.py $(MIGRATIONS_DIR)

seed: ## Load the development dataset (slow: 8M invoice lines)
	psql "$(DATABASE_URL)" -v ON_ERROR_STOP=1 -f tools/seed.sql

images: ## Build the api image
	docker build -t tally-api:dev .
