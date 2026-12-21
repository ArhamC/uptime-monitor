# --- Build stage: compile a static binary ---
FROM golang:1.27-alpine AS build
WORKDIR /src

# Download dependencies first so Docker can cache this layer.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO_ENABLED=0 works because the SQLite driver is pure Go.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /uptime-monitor ./cmd/server

# --- Run stage: a tiny image with just the binary ---
FROM alpine:3.21
RUN apk add --no-cache ca-certificates su-exec \
 && adduser -D -u 10001 app \
 && mkdir -p /data && chown app:app /data
COPY --from=build /uptime-monitor /usr/local/bin/uptime-monitor
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh

WORKDIR /data
ENV PORT=8080 DB_PATH=/data/uptime.db
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://localhost:8080/healthz || exit 1
# The entrypoint starts as root only to fix the data folder's owner, then
# runs the app as the unprivileged "app" user.
ENTRYPOINT ["docker-entrypoint.sh"]
