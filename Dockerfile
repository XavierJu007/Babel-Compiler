FROM golang:1.27-alpine AS builder

ARG BABEL_VERSION=""
ARG BABEL_COMMIT="unknown"

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN ver="${BABEL_VERSION:-$(tr -d '\r\n' < VERSION)}" \
    && commit="${BABEL_COMMIT:-unknown}" \
    && CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false \
       -ldflags="-s -w -X main.version=${ver} -X main.commit=${commit}" \
       -o /out/babel ./babel-go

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
ENV BABEL_SERVE_ADDR=0.0.0.0:8080

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD addr="${BABEL_SERVE_ADDR:-127.0.0.1:8080}"; case "$addr" in :*) addr="127.0.0.1$addr" ;; 0.0.0.0:*) addr="127.0.0.1:${addr#0.0.0.0:}" ;; "[::]:"*) addr="[::1]:${addr#\[::\]:}" ;; esac; http_proxy="" HTTP_PROXY="" all_proxy="" ALL_PROXY="" wget -qO- "http://${addr}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/bin/sh", "-c", "if [ \"$#\" -eq 0 ]; then exec /usr/local/bin/babel serve; else case \"$1\" in init|install|uninstall|upgrade|update|daemon|daemons|status|serve|config|cache|version|help|completion|wrap|mcp|service|doctor|analyze|-h|-help|--help|-V|-v|-version|--version|--update|-update|--lang|--lang=*|-lang|-lang=*|--config|--config=*|-config|-config=*|--color|-color|--no-color|-no-color|-serve|-serve=*|--serve|--serve=*) exec /usr/local/bin/babel \"$@\" ;; *) exec /usr/local/bin/babel -serve \"${BABEL_SERVE_ADDR:-0.0.0.0:8080}\" \"$@\" ;; esac; fi", "babel-entrypoint"]
