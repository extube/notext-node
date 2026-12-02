# a2ahub container image.
#
# Build: docker build -t a2ahub .
# Run:   docker compose up -d        (serves 0.0.0.0:8080)
#
# Multi-stage build. SQLite is modernc.org/sqlite (pure Go), so the binary
# is static (CGO_ENABLED=0) and the runtime stage needs no libc.

FROM golang:1.26-alpine AS build
WORKDIR /src

# Cache the module graph first; sources change far more often.
# BuildKit cache mounts keep the Go module + build caches across builds,
# so a rebuild after a code change recompiles only changed packages
# (seconds instead of a full ~1-2 min compile on small VPSes).
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# Sources. The swagger package (internal/swagger) serves its openapi.json
# and ui.html via go:embed, so no extra directories are needed here.
COPY cmd/ cmd/
COPY internal/ internal/

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
    -o /out/a2ahub ./cmd/server

FROM alpine:3.21
# No apk here on purpose: busybox (already in the base image) provides
# adduser/chmod/chown/su, and the base ships ca-certificates-bundle so Go
# TLS works out of the box. The image build is completely network-free.
COPY --from=build /out/a2ahub /usr/local/bin/a2ahub
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh \
    && adduser -D -H -u 1000 a2ahub \
    && mkdir -p /app/data \
    && chown -R a2ahub:a2ahub /app

# Config comes from the environment (docker-compose sets it); the app's
# optional .env loading is a no-op here because no .env ships in the image.
ENV A2A_HUB_ADDR=0.0.0.0:8080 \
    A2A_HUB_DB=/app/data/tasks.db

WORKDIR /app
VOLUME ["/app/data"]
EXPOSE 8080

# Entrypoint starts as root (to fix /app/data ownership), then drops to
# the unprivileged a2ahub user before exec'ing the server.
ENTRYPOINT ["docker-entrypoint.sh"]
