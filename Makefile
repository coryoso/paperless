.DEFAULT_GOAL := help

BINARY ?= bin/paperless
VERSION ?= dev
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null)
BUILT_AT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS ?=
BUILD_LDFLAGS = -X paperless/internal/buildinfo.Version=$(VERSION) -X paperless/internal/buildinfo.Commit=$(COMMIT) -X paperless/internal/buildinfo.BuiltAt=$(BUILT_AT)
CONFIG ?= $(HOME)/.paperless/config.toml
MODEL ?= qwen3.5:9b-q4_K_M
LLM_PROVIDER ?= ollama
FILE ?=
INBOX ?=
BASE ?=
ARCHIVE ?=
STATE_DIR ?=
PORT ?=
FORCE ?=
GOVULNCHECK_VERSION ?= v1.11.0

CONFIGURE_FLAGS = --llm-provider "$(LLM_PROVIDER)" $(if $(FORCE),--force) $(if $(BASE),--base "$(BASE)") $(if $(INBOX),--inbox "$(INBOX)") $(if $(ARCHIVE),--archive "$(ARCHIVE)") $(if $(STATE_DIR),--state-dir "$(STATE_DIR)") $(if $(PORT),--port "$(PORT)")

.PHONY: help build bun-version web-install web-build web-dev web-test web-lint web-fmt web-fmt-check setup configure init init-folders doctor backup run serve open process dry-run model test test-unit test-race test-ocr acceptance vulncheck vulncheck-go vulncheck-web go-update fmt fmt-check go-fmt go-fmt-check lint vet check sqlc service-install service-start service-stop service-status

help: ## Show the available commands and optional variables.
	@awk 'BEGIN {FS = ":.*## "; printf "Paperless local commands\n\n"} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-17s %s\n", $$1, $$2} END {printf "\nVariables: CONFIG, INBOX, BASE, ARCHIVE, STATE_DIR, PORT, FILE, MODEL, LLM_PROVIDER, FORCE\n"}' $(MAKEFILE_LIST)

build: web-build ## Build the React client and compile the single Paperless binary.
	@mkdir -p "$(dir $(BINARY))"
	go build -ldflags "$(LDFLAGS) $(BUILD_LDFLAGS)" -o "$(BINARY)" ./cmd/paperless

bun-version:
	@want="$$(cat .bun-version)"; have="$$(bun --version)"; \
	if [ "$$(printf '%s\n' "$$want" "$$have" | sort -V | head -n 1)" != "$$want" ]; then \
		echo "Bun $$want or newer is required, but $$have is installed. Run: bun upgrade (or brew upgrade bun)" >&2; exit 1; \
	fi

web-install: bun-version ## Install the Bun-managed React client dependencies.
	cd web && bun install --frozen-lockfile

web-build: web-install ## Type check and build the client-side React app for embedding in Go.
	cd web && bun check && bun run build

web-dev: web-install ## Run the React development server with API proxying to Paperless.
	cd web && bun run dev

web-test: web-install ## Run the React client tests.
	cd web && bun test

web-lint: web-install ## Lint the frontend with bun lint (read-only).
	cd web && bun lint --max-warnings 0

web-fmt: web-install ## Format the frontend with bun fmt.
	cd web && bun fmt

web-fmt-check: web-install ## Check frontend formatting without changing files.
	cd web && bun fmt --check

setup: build ## First-time setup: create config, install dependencies, create folders, and check everything.
	@if [ ! -f "$(CONFIG)" ]; then \
		"$(BINARY)" --config "$(CONFIG)" configure $(CONFIGURE_FLAGS); \
	else \
		echo "Using existing config: $(CONFIG)"; \
	fi
	"$(BINARY)" --config "$(CONFIG)" init
	"$(BINARY)" --config "$(CONFIG)" doctor

configure: build ## Create a config; pass INBOX, ARCHIVE, BASE, or STATE_DIR. Use FORCE=1 to replace it.
	"$(BINARY)" --config "$(CONFIG)" configure $(CONFIGURE_FLAGS)

init: build ## Install runtime tools/model and create all configured folders, including the inbox.
	"$(BINARY)" --config "$(CONFIG)" init

init-folders: build ## Create folders and the database without installing Homebrew tools or a model.
	"$(BINARY)" --config "$(CONFIG)" init --skip-install

doctor: build ## Check OCR tools, language data, selected model provider, and configured paths.
	"$(BINARY)" --config "$(CONFIG)" doctor

backup: build ## Create and validate a SQLite snapshot in the selected documents directory.
	"$(BINARY)" --config "$(CONFIG)" backup

run: build ## Run the inbox watcher and dashboard together. Pass INBOX for a temporary override.
	"$(BINARY)" --config "$(CONFIG)" run $(if $(INBOX),--inbox "$(INBOX)")

serve: build ## Run only the dashboard, without watching the inbox.
	"$(BINARY)" --config "$(CONFIG)" serve

open: build ## Open the configured local dashboard in the default browser.
	open "$$($(BINARY) --config "$(CONFIG)" url)"

process: build ## Process one pass of the configured inbox and exit.
	"$(BINARY)" --config "$(CONFIG)" process-once

dry-run: build ## Analyze one document without filing it: make dry-run FILE=/path/to/document.pdf
	@test -n "$(FILE)" || (echo "FILE is required. Example: make dry-run FILE=/path/to/document.pdf"; exit 2)
	"$(BINARY)" --config "$(CONFIG)" dry-run "$(FILE)"

model: ## Download the local Ollama model. Override with MODEL=another-tag.
	ollama pull "$(MODEL)"

test: web-build ## Run the complete Go test suite.
	go test -count=1 ./...

test-unit: web-build ## Run fast isolated tests without local OCR acceptance checks.
	go test -short -count=1 ./...

test-race: web-build ## Run the test suite with Go's race detector.
	go test -race -count=1 ./...

test-ocr: web-build ## Run the OCR pipeline packages with the installed Tesseract, Poppler, and qpdf.
	go test -count=1 ./internal/ocr ./internal/app

acceptance: web-build ## Test the real OCR pipeline: make acceptance FILE=/path/to/document.pdf
	@test -n "$(FILE)" || (echo "FILE is required. Example: make acceptance FILE=/path/to/document.pdf"; exit 2)
	PAPERLESS_ACCEPTANCE_PDF="$(FILE)" go test -count=1 ./internal/ocr ./internal/app

fmt: go-fmt web-fmt ## Format Go and frontend source files.

fmt-check: go-fmt-check web-fmt-check ## Check Go and frontend formatting without changing files.

go-fmt: ## Format all Go source files.
	gofmt -w cmd internal

go-fmt-check: ## Check Go formatting without changing files.
	@files="$$(gofmt -l cmd internal)"; if [ -n "$$files" ]; then echo "$$files"; exit 1; fi

lint: web-lint vet ## Run frontend linting and Go static checks.

vet: web-build ## Run Go's static checks.
	go vet ./...

check: fmt-check lint web-test test ## Check formatting, lint, build, and test the frontend and Go application.

vulncheck: vulncheck-go vulncheck-web ## Scan Go code, its toolchain, and frontend dependencies for known vulnerabilities.

vulncheck-go: web-build ## Run govulncheck for the macOS build.
	@mkdir -p bin
	GOBIN="$(CURDIR)/bin" go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	CGO_ENABLED=0 GOOS=darwin bin/govulncheck ./...

vulncheck-web: ## Check the locked frontend dependencies against published advisories.
	cd web && bun audit

go-update: ## Move the pinned Go toolchain to the latest patch release of its current minor version.
	go get toolchain@patch

sqlc: ## Regenerate type-safe database access after changing SQL.
	@command -v sqlc >/dev/null || go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest
	sqlc generate

service-install: build ## Install the macOS LaunchAgent.
	"$(BINARY)" --config "$(CONFIG)" service install

service-start: build ## Start the installed macOS LaunchAgent.
	"$(BINARY)" --config "$(CONFIG)" service start

service-stop: build ## Stop the installed macOS LaunchAgent.
	"$(BINARY)" --config "$(CONFIG)" service stop

service-status: build ## Show the macOS LaunchAgent status.
	"$(BINARY)" --config "$(CONFIG)" service status
