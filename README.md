# watchpost

**The failures that hurt are silent. watchpost makes them loud.**

**What this solves, in plain words:** services rarely crash loudly — they break quietly. A backup that never runs, a site wiped by a server rebuild, a certificate that expires at 3am. Nobody notices for days. watchpost checks his live services every minute and shouts the moment one of them silently stops being fine.

**What it proves:** the failures it catches are ones that actually happened to his own projects — it is built from real incidents, not a tutorial.

The two incidents behind it:

- Atlas's nightly database backup **silently never ran for weeks** —
  the cron line was missing its `--env-file`, so every run failed
  before doing anything, and nothing anywhere said so. It was found
  by a security audit, not by monitoring.
- **buildscope was wiped by a server rebuild** on 3 Dec 2026 (the
  rebuild bootstrap predated it) and nobody noticed until a manual
  health sweep on 15 Dec — twelve days of a dead service that every
  dashboard-free check would have caught in a minute.

watchpost is a watchdog for a small fleet of live services. It polls
each target's health endpoint every minute, keeps the full check
history, and records every state change as an event. The state
machine is deliberately conservative — one blip is not an outage:

- `UNKNOWN → UP` on the first successful check
- `UP → DOWN` only after **2 consecutive failures**
- `DOWN → UP` on the first successful check

## Status

Stage 1 of 5 is built: checker core, state machine, event log,
dashboard and JSON API. Planned, **not yet built**:

- Stage 2: TLS certificate expiry + backup-freshness checks
- Stage 3: deployed-version vs GitHub main + ntfy push alerts
- Stage 4: deploy to the VPS and watch the real fleet
- Stage 5: usage guide + demo video

## Run it locally

```sh
docker compose up --build
# dashboard: http://localhost:8090
# API:       http://localhost:8090/api/targets
```

Or without Docker, against any PostgreSQL 16:

```sh
DATABASE_URL=postgres://user:pass@localhost:5432/watchpost?sslmode=disable \
TARGETS='settle|https://settle.eveningstack.com/healthz' \
go run ./cmd/watchpost
```

## HTTP surface

| Route | What it returns |
|---|---|
| `GET /healthz` | `{"ok":true}` |
| `GET /` | Dashboard: per-target state badge, last check, latency, consecutive failures, 24h uptime %, latest 20 events |
| `GET /api/targets` | Targets with current state as JSON |
| `GET /api/events` | Latest state transitions as JSON |

## Config

| Env | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | — | PostgreSQL DSN. No in-memory fallback, by design: a watchdog that forgets on restart fakes the history it exists to keep. |
| `PORT` | no | `8090` | HTTP listen port |
| `TARGETS` | no | — | Comma-separated `name\|healthURL` pairs, seeded into the registry at startup |

Each target polls every 60 seconds (per-target `interval_seconds`
column, default 60). A check succeeds only on HTTP 200, with a 10s
timeout; every check is stored, transitions additionally write an
event row.

## Stack

Go (stdlib + pgx) and PostgreSQL, server-rendered UI — one binary,
the same shape as [modelgate](https://github.com/TanSayHuan1999/modelgate)
and [breakwater](https://github.com/TanSayHuan1999/breakwater).

## License

MIT
