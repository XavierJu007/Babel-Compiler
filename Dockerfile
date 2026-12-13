FROM golang:1.27-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/babel ./babel-go

FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && addgroup -S babel \
    && adduser -S -G babel -h /data babel \
    && mkdir -p /data \
    && chown babel:babel /data

COPY --from=builder /out/babel /usr/local/bin/babel

USER babel
WORKDIR /data
ENV HOME=/data

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD addr="${BABEL_SERVE_ADDR:-127.0.0.1:8080}"; case "$addr" in :*) addr="127.0.0.1$addr" ;; 0.0.0.0:*) addr="127.0.0.1:${addr#0.0.0.0:}" ;; "[::]:"*) addr="[::1]:${addr#\[::\]:}" ;; esac; wget -qO- "http://${addr}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/bin/sh", "-c", "case \"${1:-}\" in doctor|wrap|service|mcp|analyze|-h|-help|--help|-version|--version) exec /usr/local/bin/babel \"$@\" ;; *) exec /usr/local/bin/babel -serve \"${BABEL_SERVE_ADDR:-0.0.0.0:8080}\" \"$@\" ;; esac", "babel-entrypoint"]
