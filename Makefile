SHELL := /bin/sh

DATABASE_URL   ?= postgres://tally:tally@localhost:5432/tally?sslmode=disable
REDIS_URL      ?= redis://localhost:6379/0
WEBHOOK_SECRET ?= local-development-secret
MIGRATIONS_DIR ?= ./migrations

# Rehearsal database: a restored copy of the 0001-seeded dataset, used to run a
# migration against production-shaped data without touching the dev database.
SCRATCH_DB     ?= tally_scratch
SCRATCH_DUMP   ?= scratch/0001-seeded.dump
SCRATCH_URL    ?= postgres://tally:tally@localhost:5432/$(SCRATCH_DB)?sslmode=disable
ADMIN_URL      ?= postgres://tally:tally@localhost:5432/postgres?sslmode=disable

.DEFAULT_GOAL := help
.PHONY: help up down reset traffic migrate api test lint check seed images scratch

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

up: ## Start postgres and redis
	docker compose up -d postgres redis

down: ## Stop the local dependencies
	docker compose down

reset: ## Drop the local volumes and start from an empty database
	docker compose down -v
	docker compose up -d postgres redis

traffic: ## Start the background checkout traffic container
	docker compose up -d traffic

# The gate runs before the runner, not only in CI: a file that would take a
# table lock must never reach a database because someone typed `make migrate`.
migrate: check ## Apply pending migrations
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

seed: ## Load the development dataset (2M invoice lines)
	psql "$(DATABASE_URL)" -v ON_ERROR_STOP=1 -f tools/seed.sql

images: ## Build the api image
	docker build -t tally-api:dev .

scratch: ## Rebuild the rehearsal database from the 0001 dump
	@test -f "$(SCRATCH_DUMP)" || { \
		echo "missing $(SCRATCH_DUMP)" >&2; \
		echo "build it: apply migrations/0001_init.sql, run tools/seed.sql, then pg_dump -Fc" >&2; \
		exit 1; \
	}
	psql "$(ADMIN_URL)" -v ON_ERROR_STOP=1 \
		-c "DROP DATABASE IF EXISTS $(SCRATCH_DB) WITH (FORCE)" \
		-c "CREATE DATABASE $(SCRATCH_DB)"
	pg_restore --no-owner --no-privileges -d "$(SCRATCH_URL)" "$(SCRATCH_DUMP)"
	psql "$(SCRATCH_URL)" -v ON_ERROR_STOP=1 -c " \
		SELECT (SELECT count(*) FROM invoices)     AS invoices, \
		       (SELECT count(*) FROM invoice_lines) AS invoice_lines, \
		       pg_size_pretty(pg_total_relation_size('invoice_lines')) AS invoice_lines_size"
	@echo "now: make migrate DATABASE_URL='$(SCRATCH_URL)'"
