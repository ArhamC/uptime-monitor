# Uptime Monitor

A self-hosted, multi-user website uptime monitor written in Go. It checks
sites in parallel, records response times in SQLite, alerts you on Discord or
by email when something goes down, and shows a live status dashboard backed
by a REST API. It ships as a single binary, with the dashboard compiled in.

![CI](https://github.com/ArhamC/uptime-monitor/actions/workflows/ci.yml/badge.svg)

## Features

- **Public homepage, no account needed**: a live status board of popular sites (Google, GitHub, Wikipedia...) that you can search, plus an instant "is it up?" check for any address
- **Concurrent monitoring**: each site runs in its own goroutine on its own interval (10s to 1h)
- **Down and recovery alerts** to a Discord webhook and/or email. A site counts as down only after 2 failed checks in a row, and the recovery alert says how long it was down
- **Optional user accounts**: sign up to add your own sites and alerts; each user sees and manages only their own
- **Live dashboard**: status, 24-hour uptime, average response time and a chart of the last 30 checks, refreshed every 5 seconds
- **REST API**: JSON endpoints for sites, checks, accounts and alert settings
- **Security**
  - bcrypt password hashing
  - Random session tokens, stored only as SHA-256 hashes and sent in HttpOnly, SameSite cookies
  - Per-IP rate limiting on login and sign-up
  - Security headers, including a Content-Security-Policy
  - SSRF protection: on public servers, checks to private or internal IPs are refused at the socket level
- **Operations**
  - Numbered schema migrations
  - Graceful shutdown
  - Automatic pruning of old results
  - Health check endpoint
  - Multi-stage Docker image that runs as a non-root user
  - Fly.io config
- **Tested**: unit and HTTP tests, plus a race-detector run and a container smoke test in CI

## Architecture

```
cmd/server/        entry point: config, wiring, graceful shutdown
internal/monitor/  Checker (one HTTP check, SSRF-safe dialer) + Manager (a goroutine per site,
                   each with a small up/down state machine)
internal/alert/    Discord + SMTP senders, and a Dispatcher that routes events to a site's owner
internal/store/    SQLite persistence and migrations: users, sessions, sites, checks
internal/api/      REST handlers, auth/session middleware, rate limiter
web/static/        dashboard (HTML/CSS/vanilla JS), embedded with go:embed
```

```
          ┌──────────── Manager ────────────┐
          │ goroutine ─ ticker ─ HTTP check │──┐          ┌──▶ Discord
          │ goroutine ─ ticker ─ HTTP check │──┼─▶ alert ─┤
          │ goroutine ─ ticker ─ HTTP check │──┘   on     └──▶ Email
          └────────────────┬────────────────┘  change
                           ▼
                        SQLite ◀── REST API ◀── Dashboard
```

The packages talk through small interfaces (`monitor.Recorder`, `monitor.Alerter`,
`api.Scheduler`, `api.Alerts`), so each one can be tested on its own with fakes.

## Running it locally

Requires Go 1.22 or newer.

```bash
go run ./cmd/server
```

Open <http://localhost:8080>. The homepage shows the public status board
right away; create an account to add your own sites.

### Configuration

| Variable            | Default     | Meaning                                                      |
|---------------------|-------------|--------------------------------------------------------------|
| `PORT`              | `8080`      | HTTP port                                                    |
| `DB_PATH`           | `uptime.db` | SQLite database file                                         |
| `RETENTION`         | `168h`      | How long check results are kept                              |
| `ALLOW_SIGNUP`      | `true`      | Let anyone create an account                                 |
| `TRUST_PROXY`       | `false`     | Trust `X-Forwarded-*` / `Fly-Client-IP` (behind a proxy only) |
| `BLOCK_PRIVATE_IPS` | `false`     | Refuse to check private/internal IPs (**set on public servers**) |
| `DEMO_SITES`        | `true`      | Add popular sites to the public homepage on first run        |
| `SMTP_HOST`         |             | Mail server; setting this turns on email alerts              |
| `SMTP_PORT`         | `587`       | Mail server port (STARTTLS)                                  |
| `SMTP_USERNAME`     |             | Mail server login                                            |
| `SMTP_PASSWORD`     |             | Mail server password                                         |
| `SMTP_FROM`         |             | Sender, e.g. `Uptime Monitor <alerts@example.com>`           |

Discord alerts need no server setup: each user pastes a webhook URL from
their Discord channel (channel settings → Integrations → Webhooks) into the
dashboard's **Alerts** panel.

### With Docker

```bash
docker build -t uptime-monitor .
docker run -p 8080:8080 -v uptime-data:/data uptime-monitor
```

## Deploying to Fly.io

[`fly.toml`](fly.toml) is ready to use. It mounts a volume for the database,
keeps one machine always running (a monitor can't sleep), and turns on
`TRUST_PROXY` and `BLOCK_PRIVATE_IPS`.

```bash
fly auth login
fly launch --copy-config --no-deploy      # pick an app name and region
fly volumes create uptime_data --size 1   # same region as the app
fly deploy
```

Optional, for email alerts:

```bash
fly secrets set SMTP_HOST=smtp.example.com SMTP_USERNAME=... SMTP_PASSWORD=... SMTP_FROM="Uptime <alerts@example.com>"
```

To run a private instance, create your account and then `fly secrets set ALLOW_SIGNUP=false`.

## API

The public routes need no login. All `/api/sites` and `/api/settings` routes
require a session cookie from logging in.

| Method   | Path                            | Description                                   |
|----------|---------------------------------|-----------------------------------------------|
| `GET`    | `/api/public/sites?q=`          | Public status board, optionally searched      |
| `POST`   | `/api/check`                    | Check any URL once, right now (rate limited)  |
| `POST`   | `/api/auth/register`            | Create an account and log in                  |
| `POST`   | `/api/auth/login`               | Log in (sets the session cookie)              |
| `POST`   | `/api/auth/logout`              | Log out                                       |
| `GET`    | `/api/auth/me`                  | The logged-in user                            |
| `GET`    | `/api/sites`                    | Your sites with status, 24h stats and history |
| `POST`   | `/api/sites`                    | Add a site                                    |
| `GET`    | `/api/sites/{id}`               | One site with status                          |
| `DELETE` | `/api/sites/{id}`               | Stop monitoring and delete a site             |
| `GET`    | `/api/sites/{id}/checks?limit=` | Raw check results, newest first (max 1000)    |
| `GET`    | `/api/settings`                 | Your alert settings                           |
| `PUT`    | `/api/settings`                 | Set Discord webhook and alert email           |
| `POST`   | `/api/settings/test`            | Send a test alert                             |
| `GET`    | `/healthz`                      | Health check                                  |

Example:

```bash
curl -c cookies.txt -X POST localhost:8080/api/auth/register \
  -H "Content-Type: application/json" \
  -d '{"email":"me@example.com","password":"a long password"}'

curl -b cookies.txt -X POST localhost:8080/api/sites \
  -H "Content-Type: application/json" \
  -d '{"name":"Go website","url":"https://go.dev","interval_seconds":30}'
```

A site counts as **up** when it answers with a status code below 400 within 10 seconds.

## Tests

```bash
go test ./...          # all tests
go test -race ./...    # with the race detector (needs a C compiler on Windows)
```

The tests use `httptest` servers in place of real websites and Discord, and
an in-memory SQLite database, so they run offline in a couple of seconds.
