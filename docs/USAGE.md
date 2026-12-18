# watchpost — usage & integration guide

watchpost watches a small fleet of live services and makes silent
failures loud: a service that stops answering, a TLS certificate
about to expire, a backup that stopped landing, or a deployment
that fell behind its repo. This guide covers running it, pointing
it at your services, wiring the two optional contracts, and reading
its API.

Live instance: https://watchpost.eveningstack.com
(watching 8 services; health + certificate checks)

## Quickstart (Docker)

```sh
git clone https://github.com/TanSayHuan1999/watchpost
cd watchpost
docker compose up --build
# dashboard: http://localhost:8090
# API:       http://localhost:8090/api/targets
```

That starts watchpost plus its own PostgreSQL 16. With no
configuration it watches nothing — add targets next.

## Point it at your services

Targets are declared in one environment variable, `TARGETS`,
seeded into the registry at startup. Each entry is
`name|healthURL`, entries separated by commas:

```sh
TARGETS='api|https://api.example.com/healthz,web|https://example.com/healthz'
```

- The health URL must return **HTTP 200** when the service is
  fine. Anything else (or no answer within 10 seconds) is a
  failure.
- Each target is polled **every 60 seconds**. One failure is a
  blip; **2 failures in a row** flips it to DOWN and fires an
  alert. The first success after that flips it back UP and fires
  a recovery alert.
- For HTTPS targets the certificate is re-read **hourly**. Alerts
  fire once when it enters the **≤14 days** zone, again at
  **≤7 days**, and once at expiry. Renewing re-arms the warnings.

With Docker Compose, put `TARGETS` (and the alert settings below)
in a file named `env` next to `docker-compose.yml` — see
`env.example` for the annotated template — then
`docker compose up --build` again.

## Phone alerts (ntfy)

Alerts go to [ntfy](https://ntfy.sh), a free push-notification
service with no accounts. The topic name is the only credential,
so make it unguessable:

```sh
# 1. generate a topic name
openssl rand -hex 16        # e.g. 9f2c…(32 hex chars)

# 2. install the ntfy app (iOS/Android), subscribe to
#    watchpost-<that string>

# 3. tell watchpost (in ./env or your environment)
NTFY_TOPIC=watchpost-<that string>
```

Every alert-worthy event — DOWN, recovery, certificate warnings,
stale/fresh backup, version drift/catch-up — pushes one message.
Each attempt is recorded on the event as `sent`, `failed`, or
`not_configured`, visible on the dashboard and `/api/events`. If
`NTFY_TOPIC` is unset, watchpost still records every would-be
alert as `ntfy not configured` instead of dropping it silently.
Self-hosting ntfy works too: set `NTFY_SERVER` to your server.

> iPhone note: after subscribing, check
> **Settings → Notifications → ntfy** — Lock Screen, Notification
> Centre and Banners must be ticked, or alerts arrive silently
> inside the app with no pop-up.

## Optional: backup-freshness check

If a service (or a small sidecar next to it) can report when its
last backup finished, watchpost will shout when backups stop
landing. Add two suffixes to the target entry:

```sh
TARGETS='atlas|https://atlas.example.com/healthz|fresh=https://atlas.example.com/freshness|max_age=93600'
```

The freshness URL must return HTTP 200 with one JSON field, the
time the last successful backup completed (RFC3339):

```json
{"last_backup_at": "2026-12-18T03:00:00Z"}
```

- Polled every **10 minutes**. Older than `max_age` seconds
  (default **93600 = 26h**, so a nightly backup may run 2h late)
  means STALE and fires `backup_stale`; a new backup fires
  `backup_fresh`.
- A backup that has **never been observed** counts as stale —
  unprovable is not fresh.
- If the freshness endpoint itself dies, watchpost keeps judging
  from the last timestamp it saw, so a dead endpoint cannot mask
  a backup ageing out.

## Optional: version-drift check

If a service can report which commit it was built from, watchpost
compares it against the head of `main` in its GitHub repo — the
"deployed ≠ latest" failure that looks like success. Add both
suffixes (they are required together):

```sh
TARGETS='settle|https://settle.example.com/healthz|version=https://settle.example.com/version|repo=you/settle'
```

The version URL must return HTTP 200 with one JSON field, full or
short commit sha:

```json
{"commit": "09c2e2c"}
```

- Compared every **30 minutes** against
  `GET /repos/<owner/name>/commits/main` on the GitHub API.
- An exact match is CURRENT; a deployed **short sha that prefixes**
  the head sha (≥4 characters, e.g. `git rev-parse --short HEAD`
  output baked in at build time) also counts as current.
- Anything else is BEHIND: `version_drift` on entering,
  `version_current` on catching up. Drift shows as a warning on
  the dashboard, never as an outage.
- If either side cannot be fetched, the poll is UNKNOWN and stays
  silent — no comparison, no accusation.
- Unauthenticated GitHub calls work; set `GITHUB_TOKEN` only to
  raise the rate limit. `GITHUB_API_BASE` points at GitHub
  Enterprise (or a test stub).

## Reading the API

| Route | Returns |
|---|---|
| `GET /healthz` | `{"ok":true}` — watchpost's own health |
| `GET /` | Dashboard: per-target badge (worst of health/cert/backup/version), each component, last check, latency, 24h uptime %, latest 20 events with alert outcomes. Reload for the newest check; it does not auto-refresh. |
| `GET /api/targets` | Targets with current state as JSON: health state, cert days left, freshness verdict, deployed/head commits, version verdict, computed `overall_status` |
| `GET /api/events` | Latest transitions/alerts as JSON. `type` is one of `health`, `cert_expiring`, `cert_expired`, `backup_stale`, `backup_fresh`, `version_drift`, `version_current`; alert-worthy events carry `alert_status` (`sent`, `failed`, `not_configured`) |

Example — is anything down right now?

```sh
curl -s https://watchpost.eveningstack.com/api/targets
```

## Configuration reference

| Env | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | — | PostgreSQL DSN. No in-memory fallback, by design: a watchdog that forgets on restart fakes the history it exists to keep. (Docker Compose sets this for you.) |
| `PORT` | no | `8090` | HTTP listen port |
| `TARGETS` | no | — | Comma-separated `name\|healthURL` entries with optional `\|fresh=…\|max_age=…` and `\|version=…\|repo=…` suffixes, as above |
| `NTFY_TOPIC` | no | — | ntfy topic for alerts. Unset = attempts recorded as `ntfy not configured`, never dropped |
| `NTFY_SERVER` | no | `https://ntfy.sh` | ntfy server base URL |
| `GITHUB_TOKEN` | no | — | Raises GitHub API rate limit for version checks |
| `GITHUB_API_BASE` | no | `https://api.github.com` | GitHub API base (Enterprise / tests) |

Running without Docker needs Go and any PostgreSQL 16:

```sh
DATABASE_URL=postgres://user:pass@localhost:5432/watchpost?sslmode=disable \
TARGETS='api|https://api.example.com/healthz' \
go run ./cmd/watchpost
```

## What watchpost deliberately does not do

- **No auto-refresh, no accounts, no multi-user.** One operator,
  one dashboard, reload to refresh.
- **No paging/escalation.** One push per event, one retry on a
  failed send, every attempt recorded. If you need on-call
  rotations, this is the wrong tool.
- **It only knows what targets expose.** Health and certificates
  work for any HTTPS service; backup and version verdicts stay
  blank (`—`) until a target serves those two contracts.
