-- watchpost schema (stage 3): deployed-version drift + ntfy alerts.
-- Idempotent like 001/002: applied at every boot.

-- Version configuration (from TARGETS suffixes) and the latest
-- version observation live on the target row. version_state is ''
-- before the first version poll, then CURRENT, BEHIND or UNKNOWN
-- (a poll that could not fetch one of the two commits).
ALTER TABLE targets ADD COLUMN IF NOT EXISTS version_url TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS version_repo TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS deployed_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS head_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS version_state TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS version_checked_at TIMESTAMPTZ;

CREATE TABLE IF NOT EXISTS version_checks (
    id           BIGSERIAL PRIMARY KEY,
    target_id    BIGINT NOT NULL REFERENCES targets(id),
    checked_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    deployed_sha TEXT NOT NULL DEFAULT '',
    head_sha     TEXT NOT NULL DEFAULT '',
    state        TEXT NOT NULL DEFAULT '',
    error        TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS version_checks_target_time ON version_checks (target_id, checked_at DESC);

-- One row per alert attempt, tied to the event that triggered it.
-- A row exists for every alert-worthy event once the dispatcher has
-- seen it — including ok=false with error 'ntfy not configured', so
-- a missing NTFY_TOPIC is visible in the data, never a silent drop.
CREATE TABLE IF NOT EXISTS alerts (
    id       BIGSERIAL PRIMARY KEY,
    event_id BIGINT NOT NULL REFERENCES events(id),
    channel  TEXT NOT NULL DEFAULT 'ntfy',
    sent_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    ok       BOOLEAN NOT NULL DEFAULT false,
    error    TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS alerts_event ON alerts (event_id);
