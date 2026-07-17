# Single-image build: the Go server with the React SPA embedded.
# Stage 1 builds the SPA, stage 2 compiles the server with -tags embed_ui
# (mirrors `make server-embed`), stage 3 is a small runtime.
#
# Build:  docker build --build-arg VERSION=1.0.123 -t batonboard .
# Run:    docker run -p 8080:8080 -e DB_DRIVER=mysql -e DB_SERVICE_HOST=... batonboard
#
# syntax=docker/dockerfile:1

# ---- Stage 1: build the SPA -> /app/frontend/dist ----
# Pull the Node base from the AWS ECR Public mirror of Docker Hub's official
# images — avoids Docker Hub's unauthenticated pull-rate limit (429) on
# shared CI egress IPs.
FROM public.ecr.aws/docker/library/node:20-alpine AS frontend
WORKDIR /app/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
# VITE_BASE_PATH bakes the URL prefix into asset URLs + import.meta.env.BASE_URL
# (empty = served at root; e.g. "/kanban" when path-routed behind a shared
# host). Must match the server's BASE_PATH env at runtime.
ARG VITE_BASE_PATH=""
RUN VITE_BASE_PATH="$VITE_BASE_PATH" npm run build

# ---- Stage 2: build the Go server with the SPA embedded ----
# ECR Public mirror of the official golang image (same rationale as the node
# stage). The tag tracks backend-go/go.mod's Go version.
FROM public.ecr.aws/docker/library/golang:1.25-alpine AS backend
ENV CGO_ENABLED=0
WORKDIR /app/backend-go
COPY backend-go/go.mod backend-go/go.sum ./
RUN go mod download
COPY backend-go/ ./
# Stage the built SPA where //go:embed all:dist expects it, and the browser
# extension source where extbundle's //go:embed expects it, then compile with
# both embed tags so the binary serves the dashboard (no FRONTEND_DIR) and can
# hand out the extension via /extension.zip.
COPY --from=frontend /app/frontend/dist ./internal/webui/dist
COPY extension/ ./internal/extbundle/dist
ARG VERSION=dev
RUN go build -tags embed_ui,embed_extension -ldflags "-X main.version=${VERSION}" -o /out/server ./cmd/server
# Cross-compile the daemon for the platforms the server hands out via
# /install.sh + /dl/daemon/{os}/{arch}. CGO is already off (pure-Go), so these
# all build from this one stage. Stripped (-s -w) to keep the image lean.
# The daemon's version comes from cmd/daemon/VERSION (embedded via go:embed),
# decoupled from the server VERSION arg — so no daemonVersion ldflag. We copy
# that same file into the dist dir so the server can read back the version of
# the binaries it serves (the "latest daemon" the update check compares against,
# see config.LatestDaemonVersion); without it the check stays disabled.
RUN set -eux; \
    for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do \
      os="${t%/*}"; arch="${t#*/}"; \
      GOOS="$os" GOARCH="$arch" go build -ldflags "-s -w" \
        -o "/out/daemon/batonboard-daemon-$os-$arch" ./cmd/daemon; \
    done; \
    cp cmd/daemon/VERSION /out/daemon/VERSION

# ---- Stage 3: minimal runtime ----
# alpine (not distroless): the server shells out to `git` for marketplace
# clones, and needs CA certs for outbound HTTPS (Jira/GitHub/Teams).
# ECR Public mirror (same official image) to dodge Docker Hub's 429 rate limit.
FROM public.ecr.aws/docker/library/alpine:3.20
RUN apk add --no-cache ca-certificates git tini \
    && adduser -D -u 10001 app
COPY --from=backend /out/server /usr/local/bin/batonboard-server
# Daemon binaries served by /install.sh + /dl/daemon/{os}/{arch}.
COPY --from=backend /out/daemon /opt/batonboard/daemon
# Default plugin marketplaces baked in at build time: clone each repo into
# marketplace-seed/<repo>/ before `docker build` when the server's runtime
# network can't clone them itself. The server reads each manifest straight
# from its baked path; no runtime clone. Empty on plain builds (just
# .gitkeep) -> nothing is seeded. Set DEFAULT_MARKETPLACE_BAKED_PATH
# (comma-separated, index-aligned with DEFAULT_MARKETPLACE_URL) per
# environment to enable it.
COPY marketplace-seed /opt/batonboard/marketplace
# /data holds the archive cache + marketplace clones (server.db too, only when
# DB_DRIVER=sqlite). Mount a volume here in production.
ENV PORT=8080 \
    HOST=0.0.0.0 \
    DATA_DIR=/data \
    ARCHIVE_DIR=/data/archives \
    DAEMON_DIST_DIR=/opt/batonboard/daemon
RUN mkdir -p /data && chown -R app:app /data
USER app
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/sbin/tini", "--"]
CMD ["batonboard-server"]
