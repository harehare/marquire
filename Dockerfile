# syntax=docker/dockerfile:1

# --- mq-db: the engine Marquire runs for every database --------------------------------------
FROM rust:1-bookworm AS mqdb
ARG MQDB_VERSION=0.5.0
RUN cargo install mq-db --version "${MQDB_VERSION}" --locked --root /out

# --- The web console: React, built to static files the Go binary embeds ---------------------
FROM node:24-bookworm-slim AS console
WORKDIR /src/internal/console/ui
COPY internal/console/ui/package.json internal/console/ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY internal/console/ui/ ./
# Vite writes to ../web, that is /src/internal/console/web.
RUN npm run build

# --- Marquire: one static Go binary ----------------------------------------------------------
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=console /src/internal/console/web ./internal/console/web
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/marquire ./cmd/marquire \
 && mkdir /out/data

# --- Runtime ---------------------------------------------------------------------------------
# Distroless: no shell and no package manager, only glibc (mq-db needs it), CA certificates and
# time zones. Keep the Debian release in step with the mq-db build stage.
FROM gcr.io/distroless/cc-debian12
COPY --from=mqdb /out/bin/mq-db /usr/local/bin/mq-db
COPY --from=build /out/marquire /usr/local/bin/marquire
# There is no mkdir here, so the empty data directory comes from the build stage.
COPY --from=build --chown=10001:10001 /out/data /data

USER 10001:10001
# Mount a volume at /data. There is no VOLUME line: some hosts refuse to build one.
ENV HOME=/data \
    MARQUIRE_DATA_DIR=/data \
    MARQUIRE_ADDR=0.0.0.0:8080 \
    MARQUIRE_MQDB_BIN=/usr/local/bin/mq-db
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 \
  CMD ["marquire", "healthcheck", "--url", "http://127.0.0.1:8080/healthz"]
ENTRYPOINT ["marquire"]
CMD ["serve"]
