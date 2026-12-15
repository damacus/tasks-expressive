# syntax=docker/dockerfile:1.29

# ---------------------------------------------------------------------------
# Stage 0: Compile Tailwind CSS (architecture-independent static asset build)
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /src

COPY web/build/package*.json ./web/build/
RUN --mount=type=cache,target=/root/.npm \
    cd web/build && \
    if [ -f package-lock.json ]; then \
      npm ci --no-audit --no-fund; \
    else \
      npm install --no-audit --no-fund; \
    fi

COPY web/ ./web/
RUN cd web/build && npm run build

# ---------------------------------------------------------------------------
# Stage 1: Cross-compile static Go binary with embedded frontend assets
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
WORKDIR /src

ARG TARGETOS
ARG TARGETARCH

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .
COPY --from=frontend /src/web/css/tailwind.css ./web/css/tailwind.css

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/tasks-expressive ./cmd/server

# ---------------------------------------------------------------------------
# Stage 2: Minimal non-root distroless runtime (includes CA certs & tzdata)
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.source="https://github.com/damacus/tasks-expressive" \
      org.opencontainers.image.title="Tasks Expressive" \
      org.opencontainers.image.description="Self-hosted multi-user Material 3 Expressive tasks app with OIDC PKCE and PostgreSQL"

COPY --from=builder /out/tasks-expressive /tasks-expressive

ENV PORT=8080
EXPOSE 8080

USER 65532:65532
ENTRYPOINT ["/tasks-expressive"]
