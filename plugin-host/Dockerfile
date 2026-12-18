# syntax=docker/dockerfile:1

FROM golang:1.23-alpine AS builder

WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/plugin-host ./cmd/plugin-host && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/s2pctl ./cmd/s2pctl

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata wget && \
    mkdir -p /data /plugins-src && \
    adduser -D -u 10001 pluginhost && \
    chown -R pluginhost:pluginhost /data /plugins-src

COPY --from=builder /out/plugin-host /usr/local/bin/plugin-host
COPY --from=builder /out/s2pctl /usr/local/bin/s2pctl

USER pluginhost

ENV LISTEN_ADDR=":8088" \
    SUB2API_UPSTREAM_URL="http://sub2api:8080" \
    PLUGIN_DATA_DIR="/data" \
    PLUGIN_SOURCE_DIR="/plugins-src"

EXPOSE 8088

HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -T 3 -O /dev/null http://127.0.0.1:8088/api/plugins/health || exit 1

ENTRYPOINT ["/usr/local/bin/plugin-host"]
