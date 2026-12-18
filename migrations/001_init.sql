-- watchpost schema (stage 1). Idempotent: applied at every boot.
--
-- targets holds the registry plus each target's current state, which
-- the checker maintains as checks land. checks is the full history
-- (uptime % is computed from it). events is the transition log: one
-- row per state change, nothing else — a quiet events table means
-- nothing changed state.

CREATE TABLE IF NOT EXISTS targets (
    id                   BIGSERIAL PRIMARY KEY,
    name                 TEXT UNIQUE NOT NULL,
    health_url           TEXT NOT NULL,
    interval_seconds     INT NOT NULL DEFAULT 60,
    state                TEXT NOT NULL DEFAULT 'UNKNOWN',
    consecutive_failures INT NOT NULL DEFAULT 0,
    last_check_at        TIMESTAMPTZ,
    last_ok              BOOLEAN,
    last_status_code     INT NOT NULL DEFAULT 0,
    last_latency_ms      INT NOT NULL DEFAULT 0,
    last_error           TEXT NOT NULL DEFAULT '',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS checks (
    id          BIGSERIAL PRIMARY KEY,
    target_id   BIGINT NOT NULL REFERENCES targets(id),
    checked_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    ok          BOOLEAN NOT NULL,
    status_code INT NOT NULL DEFAULT 0,
    latency_ms  INT NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS checks_target_time ON checks (target_id, checked_at DESC);

CREATE TABLE IF NOT EXISTS events (
    id         BIGSERIAL PRIMARY KEY,
    target_id  BIGINT NOT NULL REFERENCES targets(id),
    from_state TEXT NOT NULL,
    to_state   TEXT NOT NULL,
    at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    detail     TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS events_at ON events (at DESC);
