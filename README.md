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

Since stage 2 it also watches the two slow silent failures:

- **TLS expiry** — every HTTPS target's certificate is re-read
  hourly. Entering the **≤14 days** zone raises a `cert_expiring`
  event, entering **≤7 days** raises it again, and an expired
  certificate raises `cert_expired` — once per crossing, never
  hourly spam. A renewal silently re-arms the thresholds.
- **Backup freshness** — a target can declare a freshness URL (see
  the contract below), polled every 10 minutes. When the last backup
  ages past the target's threshold, a `backup_stale` event fires;
  when a new backup lands, `backup_fresh`. A backup that has never
  been observed at all counts as stale — unprovable is not fresh.

The dashboard's status badge per target is the **worst** of the
three verdicts (health, cert, freshness), with each component shown
separately so the reader sees *which* thing is wrong.

## Status

Stages 1–2 of 5 are built: checker core, state machine, event log,
dashboard and JSON API; TLS certificate expiry and backup-freshness
checks. Planned, **not yet built**:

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
| `GET /` | Dashboard: per-target overall badge (worst of health/cert/backup), the three components, last check, latency, 24h uptime %, latest 20 events |
| `GET /api/targets` | Targets with current state as JSON, including cert days left, freshness verdict and the computed `overall_status` |
| `GET /api/events` | Latest transitions and alerts as JSON, each with a `type` (`health`, `cert_expiring`, `cert_expired`, `backup_stale`, `backup_fresh`) |

## Config

| Env | Required | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | yes | — | PostgreSQL DSN. No in-memory fallback, by design: a watchdog that forgets on restart fakes the history it exists to keep. |
| `PORT` | no | `8090` | HTTP listen port |
| `TARGETS` | no | — | Comma-separated target entries, seeded into the registry at startup. Format below. |

### TARGETS format

Each entry is `name|healthURL`, optionally followed by freshness
suffixes (stage 2):

```
name|healthURL[|fresh=<url>][|max_age=<seconds>]
```

```sh
TARGETS='atlas|https://atlas.eveningstack.com/healthz|fresh=https://atlas.eveningstack.com/freshness|max_age=93600,settle|https://settle.eveningstack.com/healthz'
```

- `fresh=<url>` declares the target's backup-freshness endpoint
  (contract below). Omit it and the target gets no freshness check.
- `max_age=<seconds>` is the staleness threshold for that target.
  Without it, the default is **93600 (26h)** — a nightly backup may
  run up to 2h late before it counts as missed. `max_age` without
  `fresh` is a configuration error.

Each target health-polls every 60 seconds (per-target
`interval_seconds` column, default 60). A check succeeds only on
HTTP 200, with a 10s timeout; every check is stored, transitions
additionally write an event row. Certificates of HTTPS targets are
re-read every hour; freshness URLs are polled every 10 minutes.

### Backup freshness contract

The freshness URL is a plain HTTP(S) GET endpoint the target (or a
small sidecar next to it) serves. It must return HTTP 200 with a
JSON body carrying one field — the time the last successful backup
completed, as an RFC3339 timestamp:

```json
{"last_backup_at": "2026-12-18T03:00:00Z"}
```

watchpost polls it every 10 minutes. If `now − last_backup_at`
exceeds the target's `max_age`, the target is STALE. If the endpoint
is unreachable, watchpost keeps judging from the last timestamp it
did see, so a dead freshness endpoint cannot mask a backup that
then ages out. (Atlas's on-box freshness log is adapted to this
contract in stage 4.)

## Stack

Go (stdlib + pgx) and PostgreSQL, server-rendered UI — one binary,
the same shape as [modelgate](https://github.com/TanSayHuan1999/modelgate)
and [breakwater](https://github.com/TanSayHuan1999/breakwater).

## License

MIT
