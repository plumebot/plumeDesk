FROM node:22-alpine AS frontend-builder
WORKDIR /src/frontend
RUN corepack enable && corepack prepare pnpm@10 --activate
COPY frontend/package.json frontend/pnpm-lock.yaml frontend/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm run build

FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN rm -rf ./web/dist
COPY --from=frontend-builder /src/web/dist ./web/dist
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/plume-server ./cmd/plume-server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata libcap-setcap su-exec
COPY --from=builder /out/plume-server /usr/local/bin/plume-server
RUN ln -sf /usr/local/bin/plume-server /usr/local/bin/plumedesk \
    && setcap cap_net_bind_service=+ep /usr/local/bin/plume-server \
    && apk del libcap-setcap \
    && addgroup -S -g 1000 plume \
    && adduser -S -u 1000 -G plume plume \
    && mkdir -p /data/certs /var/log/plumedesk \
    && chown -R plume:plume /data /var/log/plumedesk \
    && printf '#!/bin/sh\nset -e\nmkdir -p /data/certs /var/log/plumedesk\nif [ "$(id -u)" = "0" ]; then\n  chown -R plume:plume /data /var/log/plumedesk 2>/dev/null || true\n  exec su-exec plume /usr/local/bin/plume-server "$@"\nfi\nexec /usr/local/bin/plume-server "$@"\n' > /usr/local/bin/docker-entrypoint.sh \
    && chmod 0755 /usr/local/bin/docker-entrypoint.sh
WORKDIR /data
EXPOSE 8443/tcp 443/tcp 3478/tcp 3478/udp 49160-49259/udp
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8443/healthz || wget -qO- --no-check-certificate https://127.0.0.1:8443/healthz || wget -qO- --no-check-certificate https://127.0.0.1:443/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["-config", "/data/config.json"]
