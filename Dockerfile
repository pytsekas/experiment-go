# syntax=docker/dockerfile:1

# ---------- build stage ----------
FROM golang:1.25-alpine AS builder

WORKDIR /src

# Dependencies first: this layer is cached until go.mod/go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG VERSION=dev
# nomsgpack drops gin's unused MessagePack binding (about 6 MB); keep in step with the Makefile.
ARG GO_TAGS=nomsgpack
# Static binaries so they can run in minimal images.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
    -tags "${GO_TAGS}" \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/api ./cmd/api \
    && CGO_ENABLED=0 GOOS=linux go build \
    -tags "${GO_TAGS}" \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/ingest ./cmd/ingest \
    && echo 'app:x:10001:10001::/:/sbin/nologin' > /out/passwd

# ---------- ingest image (Pub/Sub pull worker) ----------
FROM gcr.io/distroless/static-debian12:nonroot AS ingest

COPY --from=builder /out/ingest /ingest

USER 10001:10001
ENV APP_ENV=production \
    LOG_FORMAT=json \
    HTTP_PORT=8080

ENTRYPOINT ["/ingest"]

# ---------- api image (last stage: a plain `docker build` produces it) ----------
FROM scratch AS api

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/passwd /etc/passwd
COPY --from=builder /out/api /api

USER 10001:10001
EXPOSE 8080

# Production-safe defaults: migrations are embedded in the binary but are not
# applied automatically — run `api migrate up` as a release step, or set
# MIGRATE_ON_START=true (docker compose does) to migrate on boot.
ENV APP_ENV=production \
    HTTP_HOST=0.0.0.0 \
    HTTP_PORT=8080 \
    LOG_FORMAT=json \
    MIGRATE_ON_START=false

ENTRYPOINT ["/api"]
