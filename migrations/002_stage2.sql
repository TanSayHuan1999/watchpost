-- watchpost schema (stage 2): TLS expiry + backup-freshness checks.
-- Idempotent like 001: applied at every boot.

-- Freshness configuration (from TARGETS suffixes) and the latest
-- freshness observation live on the target row, next to the health
-- state they complement.
ALTER TABLE targets ADD COLUMN IF NOT EXISTS fresh_url TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS fresh_max_age_seconds INT NOT NULL DEFAULT 0;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS fresh_state TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS last_backup_at TIMESTAMPTZ;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS fresh_checked_at TIMESTAMPTZ;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS fresh_error TEXT NOT NULL DEFAULT '';

-- Latest TLS observation. cert_alert_level is the highest cert alert
-- zone already evented (0 none, 1 <=14d, 2 <=7d, 3 expired): an event
-- fires only when a check lands in a worse zone than this, so hourly
-- checks inside one zone produce exactly one event.
ALTER TABLE targets ADD COLUMN IF NOT EXISTS cert_state TEXT NOT NULL DEFAULT '';
ALTER TABLE targets ADD COLUMN IF NOT EXISTS cert_days_left INT;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS cert_not_after TIMESTAMPTZ;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS cert_checked_at TIMESTAMPTZ;
ALTER TABLE targets ADD COLUMN IF NOT EXISTS cert_alert_level INT NOT NULL DEFAULT 0;

-- Events gain a type: 'health' for the stage-1 state transitions,
-- 'cert_expiring' / 'cert_expired', 'backup_stale' / 'backup_fresh'.
-- Existing rows are health transitions by construction.
ALTER TABLE events ADD COLUMN IF NOT EXISTS type TEXT NOT NULL DEFAULT 'health';

CREATE TABLE IF NOT EXISTS cert_checks (
    id         BIGSERIAL PRIMARY KEY,
    target_id  BIGINT NOT NULL REFERENCES targets(id),
    checked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    not_after  TIMESTAMPTZ,
    days_left  INT,
    error      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS cert_checks_target_time ON cert_checks (target_id, checked_at DESC);

CREATE TABLE IF NOT EXISTS freshness_checks (
    id             BIGSERIAL PRIMARY KEY,
    target_id      BIGINT NOT NULL REFERENCES targets(id),
    checked_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_backup_at TIMESTAMPTZ,
    age_seconds    BIGINT,
    stale          BOOLEAN NOT NULL DEFAULT false,
    error          TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS freshness_checks_target_time ON freshness_checks (target_id, checked_at DESC);
