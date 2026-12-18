# Stage 1 notes — checker core, state/events, dashboard

Built 2026-12-18. Plan: ninth showcase plan (watchpost — Deploy
Watchdog), stage 1 of 5.

## What was built

- **Target registry** (`targets` table): name, health URL,
  per-target `interval_seconds` (default 60), current state and
  last-check fields. Seeded at startup from the `TARGETS` env var
  (`name|healthURL` pairs, upsert on name). Migrations embedded and
  applied at boot, like the sibling projects.
- **Checker loop**: one goroutine per target, immediate first check
  then on its ticker. A check is a GET with a 10s timeout; success is
  HTTP 200 only. Latency (ms), status code and error are recorded for
  every check in `checks`.
- **State machine** (`monitor.Advance`, pure function): UNKNOWN→UP on
  first success; UP→DOWN only after 2 consecutive failures
  (debounce); UNKNOWN→DOWN after 2 consecutive failures; DOWN→UP on
  first success. `store.RecordResult` applies it inside the same
  transaction that inserts the check, with the target row locked
  (`SELECT ... FOR UPDATE`), and writes an `events` row on every
  transition — a check can never be recorded with the state left
  stale.
- **HTTP surface**: `GET /healthz` → `{"ok":true}`; `GET /`
  server-rendered dashboard (dark slate + teal house style): state
  badge (UP green / DOWN red / UNKNOWN grey), last check time,
  latency, consecutive failures, uptime % over the last 24h computed
  from check rows, latest 20 events; `GET /api/targets` and
  `GET /api/events` as JSON. The dashboard shows only real recorded
  data — no sample rows anywhere.
- **Config**: `DATABASE_URL` (required — no in-memory fallback, same
  reasoning as breakwater), `PORT` (default 8090), `TARGETS`.
- House scaffolding: Dockerfile, docker-compose.yml (Postgres 16 +
  app, shared `DB_PASSWORD` interpolated in one place),
  env.example, MIT LICENSE, `.github/ci.yml.pending` (the gh token
  lacks the workflow scope, so CI activates via the web UI later,
  same as the siblings).
- **README** leads with the mandated plain-language block for
  non-technical readers (Say Huan's ruling, 2026-12-18: every project
  page leads with plain words, technical depth below), followed by
  the two real incidents (Atlas backup, buildscope wipe), stage-1
  status with later stages marked planned, and run/config docs. No
  numbers line yet — uptime/alert numbers arrive with later stages.

## Test evidence

- `go vet ./...` clean, `gofmt` clean.
- Unit tests green: config parsing (incl. malformed/duplicate
  TARGETS), state machine table tests (first success, blip,
  debounce, recovery, counter reset) plus a 50-cycle flapping test
  proving a target that never fails twice in a row never goes DOWN,
  and HTTP tests for /healthz, /api/targets, /api/events and the
  dashboard's empty state. State machine also green under `-race`.
- **Integration test actually run** (not just written):
  `TestCheckerAgainstFlappingTarget` against a fresh initdb
  PostgreSQL 16 under /tmp, with the checker driving a controllable
  httptest health endpoint through up → fail → fail → fail → up.
  It pins the exact event sequence (UNKNOWN→UP, UP→DOWN, DOWN→UP,
  nothing else), the debounced middle state, and uptime computed
  from the recorded checks (2 ok of 5 = 40.0%). PASS (0.03s).
  Gated on `WATCHPOST_TEST_DATABASE_URL` for CI.
- **Binary smoke run**: built and run against the same Postgres with
  a real target (a local HTTP server): target seeded, first check
  recorded (HTTP 200, 4 ms), UNKNOWN→UP event written, dashboard and
  both JSON APIs verified by curl.

## Deviations

- UNKNOWN→DOWN after 2 consecutive failures is implemented even
  though the brief's state list only named UNKNOWN→UP explicitly: a
  target that has never once succeeded must still be able to go
  DOWN, or a dead-on-arrival service would sit at UNKNOWN forever.
- The checker re-checks any target already in the registry, not only
  ones named in the current boot's `TARGETS` — the registry is the
  source of truth; `TARGETS` only seeds/refreshes it.
