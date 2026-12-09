SHELL := /bin/bash

BIN := the-social-factory
IMAGE ?= the-social-factory
GOLANGCI_LINT ?= golangci-lint

.DEFAULT_GOAL := check

# Everything CI runs, in the same order.
.PHONY: check
check: fmt-check vet lint test

.PHONY: build
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/$(BIN)

# Reads .env when it exists, so a local run uses the same settings as compose.
.PHONY: run
run:
	@set -a; [ -f .env ] && . ./.env; set +a; go run ./cmd/$(BIN) serve

# Create an owner (or reset their password): make adduser EMAIL=you@example.com
.PHONY: adduser
adduser:
	@test -n "$(EMAIL)" || { echo "usage: make adduser EMAIL=you@example.com"; exit 2; }
	@set -a; [ -f .env ] && . ./.env; set +a; go run ./cmd/$(BIN) adduser $(EMAIL)

.PHONY: test
test:
	go test -race -count=1 ./...

.PHONY: cover
cover:
	go test -count=1 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

.PHONY: fmt
fmt:
	gofmt -w .

.PHONY: fmt-check
fmt-check:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

.PHONY: vet
vet:
	go vet ./...

.PHONY: lint
lint:
	$(GOLANGCI_LINT) run ./...

.PHONY: tidy
tidy:
	go mod tidy

.PHONY: docker-build
docker-build:
	docker build -t $(IMAGE) .

# Production-style stack: the app behind Caddy with automatic HTTPS. Needs DOMAIN and a filled .env.
.PHONY: up
up:
	docker compose up -d --build

.PHONY: down
down:
	docker compose down

.PHONY: clean
clean:
	rm -f $(BIN) coverage.out
