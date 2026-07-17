# batonboard — common dev tasks
#
# Quick start (three terminals):
#   make dev-server                         # backend on :8787
#   make dev-frontend                       # Vite SPA on :5173 with HMR
#   make dev-daemon                          # daemon: auto-pairs in browser, then runs
#                                            # (run `make dev-daemon-config BROWSE_ROOTS=...`
#                                            #  first only if you need a non-/tmp project dir)
#
# Or all-in-one (single terminal, no HMR):
#   make dev-once
#
# Login is local + password-less (LOCAL_LOGIN=1, the default): the SPA login
# screen just asks for an email — no Google/Azure OAuth setup needed. Your
# email names a workspace; logging in with the same email reuses its data.
# Pass EMAIL to also enable the one-click GET /dev/login shortcut, e.g.:
#   make dev-server EMAIL=you@example.com
# To require Google OAuth instead: LOCAL_LOGIN=0 make dev-server
#
# By default the daemon only allows /tmp/agents — see DefaultBrowseRoots in
# internal/daemonrt/dirbrowse.go. To let it touch a real project, pass:
#   make dev-daemon-config BROWSE_ROOTS=$HOME/Developer/myproject

EMAIL         ?=
SERVER_URL    ?= http://localhost:8787
DASHBOARD_URL ?= http://localhost:5173
DATA_DIR      ?= $(HOME)/.batonboard/data
DAEMON_CFG    ?= $(HOME)/.config/batonboard
# BROWSE_ROOTS is intentionally NOT defaulted. When passed, dev-daemon-config
# writes a daemon.yaml exposing that path. When omitted, no yaml is written
# and the daemon falls back to its safe code default (/tmp/agents only).

# User's network blocks proxy.golang.org + sum.golang.org. goproxy.cn works.
export GOPROXY := https://goproxy.cn,direct
export GOSUMDB := off

.DEFAULT_GOAL := help
.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# ===== Build ================================================================

.PHONY: build build-server build-daemon build-frontend
build: build-server build-daemon build-frontend ## Build server, daemon, and SPA

build-server: ## Build the server binary -> backend-go/bin/server
	cd backend-go && go build -o bin/server ./cmd/server

build-daemon: ## Build the daemon binary -> backend-go/bin/daemon
	cd backend-go && go build -o bin/daemon ./cmd/daemon

build-frontend: ## Build the SPA -> frontend/dist/
	cd frontend && npm install --silent && npm run build

# ===== Release =============================================================

.PHONY: release server-embed build-desktop
release: ## Cross-compile release artifacts -> dist/ (server w/ SPA embedded + daemon). VERSION=v1.2.3
	VERSION=$(VERSION) ./scripts/release.sh

build-desktop: ## Build the macOS app (ad-hoc signed) -> dist/Open Kanban.app. VERSION=0.0.1
	@# The app swallows SIGTERM, so force-kill any running instance before rebuilding.
	-pkill -9 -f "Open Kanban.app/Contents/MacOS/batonboard"
	VERSION=$(VERSION) ./scripts/build-desktop-app.sh

server-embed: build-frontend ## Build a single self-contained server (SPA + extension embedded) for THIS platform
	rm -rf backend-go/internal/webui/dist && cp -r frontend/dist backend-go/internal/webui/dist
	rm -rf backend-go/internal/extbundle/dist && cp -r extension backend-go/internal/extbundle/dist
	cd backend-go && go build -tags embed_ui,embed_extension -o bin/server ./cmd/server; \
	  rc=$$?; rm -rf internal/webui/dist internal/extbundle/dist; exit $$rc
	@echo "built backend-go/bin/server (SPA + extension embedded) — run it, no FRONTEND_DIR needed"

# ===== Install =============================================================

# Where to drop binaries. Defaults to ~/.local/bin (no sudo). Override with:
#   make install-daemon PREFIX=/usr/local
PREFIX ?= $(HOME)/.local

.PHONY: install install-daemon install-server uninstall
install: install-daemon install-server ## Install daemon + server to $(PREFIX)/bin

install-daemon: build-daemon ## Install daemon to $(PREFIX)/bin/batonboard-daemon
	@mkdir -p $(PREFIX)/bin
	install -m 0755 backend-go/bin/daemon $(PREFIX)/bin/batonboard-daemon
	@echo ""
	@echo "installed -> $(PREFIX)/bin/batonboard-daemon"
	@case ":$$PATH:" in *":$(PREFIX)/bin:"*) ;; \
	  *) echo ""; echo "NOTE: $(PREFIX)/bin is NOT on PATH. Add to your shell rc:"; \
	     echo "  export PATH=\"$(PREFIX)/bin:\$$PATH\"";; esac

install-server: build-server ## Install server to $(PREFIX)/bin/batonboard-server
	@mkdir -p $(PREFIX)/bin
	install -m 0755 backend-go/bin/server $(PREFIX)/bin/batonboard-server
	@echo "installed -> $(PREFIX)/bin/batonboard-server"

uninstall: ## Remove installed binaries from $(PREFIX)/bin
	rm -f $(PREFIX)/bin/batonboard-daemon $(PREFIX)/bin/batonboard-server
	@echo "removed batonboard-daemon and batonboard-server from $(PREFIX)/bin"

# ===== Cross-compile daemon for another machine ============================

# To run the daemon on a different machine, cross-compile and scp.
# Override OS / ARCH on the command line:
#   make dist-daemon GOOS=linux GOARCH=amd64
GOOS   ?= $(shell go env GOOS)
GOARCH ?= $(shell go env GOARCH)

.PHONY: dist-daemon
dist-daemon: ## Cross-compile daemon -> dist/batonboard-daemon-GOOS-GOARCH
	@mkdir -p dist
	cd backend-go && GOOS=$(GOOS) GOARCH=$(GOARCH) \
	  go build -o ../dist/batonboard-daemon-$(GOOS)-$(GOARCH) ./cmd/daemon
	@ls -lh dist/batonboard-daemon-$(GOOS)-$(GOARCH)
	@echo ""
	@echo "scp dist/batonboard-daemon-$(GOOS)-$(GOARCH) user@host:/usr/local/bin/batonboard-daemon"

# ===== Test =================================================================

.PHONY: test test-short
test: ## Run all Go tests (with -count=1)
	cd backend-go && go test ./... -count=1

test-short: ## Same but skip slow tests
	cd backend-go && go test ./... -count=1 -short

# ===== Dev (two-server mode, hot reload) ====================================

.PHONY: dev-server dev-frontend
dev-server: ## TERMINAL 1: backend on :8787 (local email login; no OAuth)
	cd backend-go && \
	  DATA_DIR=$(DATA_DIR) \
	  DEV_AUTH_BYPASS_EMAIL=$(EMAIL) \
	  go run ./cmd/server

dev-frontend: ## TERMINAL 2: Vite on :5173 with proxy to :8787
	cd frontend && npm install --silent && npm run dev

# ===== Dev (single-server mode, no HMR) =====================================

.PHONY: dev-once
dev-once: build-frontend ## Single terminal: build SPA + serve from backend
	cd backend-go && \
	  DATA_DIR=$(DATA_DIR) \
	  DEV_AUTH_BYPASS_EMAIL=$(EMAIL) \
	  go run ./cmd/server

# ===== Dev daemon (terminal 3) ==============================================

.PHONY: dev-daemon-config dev-daemon-login dev-daemon
dev-daemon-config: ## Write daemon.yaml (only if BROWSE_ROOTS=... is passed)
ifdef BROWSE_ROOTS
	@mkdir -p $(DAEMON_CFG)
	@echo "browse_roots:" > $(DAEMON_CFG)/daemon.yaml
	@echo "  - $(BROWSE_ROOTS)" >> $(DAEMON_CFG)/daemon.yaml
	@echo "wrote $(DAEMON_CFG)/daemon.yaml:"
	@cat $(DAEMON_CFG)/daemon.yaml
else
	@echo "no BROWSE_ROOTS passed — daemon will use its code default (/tmp/agents only)."
	@echo "to expose another path, e.g.:"
	@echo "  make dev-daemon-config BROWSE_ROOTS=\$$HOME/Developer/myproject"
	@if [ -f $(DAEMON_CFG)/daemon.yaml ]; then \
	  echo ""; \
	  echo "note: existing $(DAEMON_CFG)/daemon.yaml left untouched. current contents:"; \
	  cat $(DAEMON_CFG)/daemon.yaml; \
	fi
endif

dev-daemon: ## Run the daemon: auto-pairs on first run (browser), then connects
	cd backend-go && go run ./cmd/daemon run --server $(SERVER_URL)

dev-daemon-login: ## (optional) Explicitly (re)pair the daemon without running it
	cd backend-go && go run ./cmd/daemon login --server $(SERVER_URL)

# ===== DB ===================================================================

.PHONY: db reset-db tables
db: ## sqlite3 shell on the dev DB
	sqlite3 $(DATA_DIR)/server.db

reset-db: ## Wipe the dev DB + daemon creds for a clean start
	rm -f $(DATA_DIR)/server.db $(DATA_DIR)/server.db-shm $(DATA_DIR)/server.db-wal
	rm -f $(DAEMON_CFG)/credentials.json
	@echo "wiped dev DB and daemon creds. next dev-server run will recreate schema."

tables: ## List tables in the dev DB
	@sqlite3 $(DATA_DIR)/server.db ".tables"

# ===== Housekeeping =========================================================

.PHONY: tidy fmt vet clean
tidy: ## go mod tidy (goproxy.cn)
	cd backend-go && go mod tidy

fmt: ## gofmt -w
	cd backend-go && gofmt -w .

vet: ## go vet ./...
	cd backend-go && go vet ./...

clean: ## Remove built binaries + SPA dist (keeps the DB)
	rm -rf backend-go/bin frontend/dist
	@echo "removed binaries and SPA dist."
