# Uptime Monitor

A self-hosted website uptime monitor written in Go. It checks your sites in
parallel, records response times in SQLite, and shows a live status dashboard
backed by a REST API. It ships as a single binary, with the dashboard compiled in.

![CI](https://github.com/ArhamC/uptime-monitor/actions/workflows/ci.yml/badge.svg)

## Features

- **Concurrent monitoring**: each site runs in its own goroutine on its own interval (10s to 1h)
- **Live dashboard**: status, 24-hour uptime, average response time and a chart of the last 30 checks, refreshed every 5 seconds
- **REST API**: add, list, inspect and remove sites as JSON
- **Persistent storage**: SQLite through a pure-Go driver, so no C compiler is needed; old results are pruned automatically
- **Production touches**: graceful shutdown, request logging, input validation, health check endpoint
- **Tested and containerized**: unit and HTTP tests, a race-detector run in CI, and a multi-stage Docker image

## Architecture

```
cmd/server/        entry point: config, wiring, graceful shutdown
internal/monitor/  Checker (one HTTP check) + Manager (a goroutine per site)
internal/store/    SQLite persistence: sites, checks, stats, pruning
internal/api/      REST handlers + request-logging middleware
web/static/        dashboard (HTML/CSS/vanilla JS), embedded with go:embed
```

```
          ┌──────────── Manager ────────────┐
          │ goroutine ─ ticker ─ HTTP check │──┐
          │ goroutine ─ ticker ─ HTTP check │──┼──▶ SQLite ◀── REST API ◀── Dashboard
          │ goroutine ─ ticker ─ HTTP check │──┘
          └─────────────────────────────────┘
```

The packages talk through small interfaces (`monitor.Recorder`, `api.Scheduler`),
so each can be tested on its own with fakes.

## Running it

Requires Go 1.22 or newer.

```bash
go run ./cmd/server
```

Then open <http://localhost:8080> and add a site.

| Variable    | Default     | Meaning                         |
|-------------|-------------|---------------------------------|
| `PORT`      | `8080`      | HTTP port                       |
| `DB_PATH`   | `uptime.db` | SQLite database file            |
| `RETENTION` | `168h`      | How long check results are kept |

### With Docker

```bash
docker build -t uptime-monitor .
docker run -p 8080:8080 -v uptime-data:/data uptime-monitor
```

## API

| Method   | Path                          | Description                                  |
|----------|-------------------------------|----------------------------------------------|
| `GET`    | `/api/sites`                  | All sites with status, 24h stats and history |
| `POST`   | `/api/sites`                  | Add a site                                   |
| `GET`    | `/api/sites/{id}`             | One site with status                         |
| `DELETE` | `/api/sites/{id}`             | Stop monitoring and delete a site            |
| `GET`    | `/api/sites/{id}/checks?limit=` | Raw check results, newest first (max 1000) |
| `GET`    | `/healthz`                    | Health check                                 |

Example:

```bash
curl -X POST localhost:8080/api/sites \
  -H "Content-Type: application/json" \
  -d '{"name":"Go website","url":"https://go.dev","interval_seconds":30}'
```

A site counts as **up** when it answers with a status code below 400 within 10 seconds.

## Tests

```bash
go test ./...          # all tests
go test -race ./...    # with the race detector (needs a C compiler on Windows)
```

The tests use `httptest` servers in place of real websites and an in-memory
SQLite database, so they run offline in about a second.
