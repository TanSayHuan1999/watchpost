// Package store is watchpost's PostgreSQL persistence. It implements
// monitor.Store; the state machine itself lives in monitor.Advance and
// is applied here, inside the same transaction that records the check.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
)

// PostgresStore implements monitor.Store against PostgreSQL.
type PostgresStore struct {
	Pool *pgxpool.Pool
}

// SeedTargets inserts the configured targets, refreshing the health
// URL and the freshness and version declarations of any that
// already exist. New targets start UNKNOWN with the default 60s
// interval.
func (s *PostgresStore) SeedTargets(ctx context.Context, seeds []monitor.Target) error {
	for _, t := range seeds {
		if _, err := s.Pool.Exec(ctx, `
			INSERT INTO targets (name, health_url, fresh_url, fresh_max_age_seconds,
			                     version_url, version_repo)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (name) DO UPDATE
			   SET health_url = EXCLUDED.health_url,
			       fresh_url = EXCLUDED.fresh_url,
			       fresh_max_age_seconds = EXCLUDED.fresh_max_age_seconds,
			       version_url = EXCLUDED.version_url,
			       version_repo = EXCLUDED.version_repo`,
			t.Name, t.HealthURL, t.FreshURL, t.FreshMaxAgeSeconds,
			t.VersionURL, t.VersionRepo); err != nil {
			return fmt.Errorf("seeding target %q: %w", t.Name, err)
		}
	}
	return nil
}

const targetColumns = `
	t.id, t.name, t.health_url, t.interval_seconds, t.state,
	t.consecutive_failures, t.last_check_at, t.last_ok,
	t.last_status_code, t.last_latency_ms, t.last_error,
	(SELECT 100.0 * count(*) FILTER (WHERE c.ok) / NULLIF(count(*), 0)
	   FROM checks c
	  WHERE c.target_id = t.id AND c.checked_at > now() - interval '24 hours'),
	t.fresh_url, t.fresh_max_age_seconds, t.fresh_state, t.last_backup_at,
	t.fresh_checked_at, t.fresh_error,
	t.cert_state, t.cert_days_left, t.cert_not_after, t.cert_checked_at,
	t.version_url, t.version_repo, t.deployed_sha, t.head_sha,
	t.version_state, t.version_checked_at`

func scanTarget(row pgx.Row) (monitor.Target, error) {
	var t monitor.Target
	err := row.Scan(&t.ID, &t.Name, &t.HealthURL, &t.IntervalSeconds, &t.State,
		&t.ConsecutiveFailures, &t.LastCheckAt, &t.LastOK,
		&t.LastStatusCode, &t.LastLatencyMs, &t.LastError, &t.Uptime24hPct,
		&t.FreshURL, &t.FreshMaxAgeSeconds, &t.FreshState, &t.LastBackupAt,
		&t.FreshCheckedAt, &t.FreshError,
		&t.CertState, &t.CertDaysLeft, &t.CertNotAfter, &t.CertCheckedAt,
		&t.VersionURL, &t.VersionRepo, &t.DeployedSHA, &t.HeadSHA,
		&t.VersionState, &t.VersionCheckedAt)
	return t, err
}

// ListTargets returns every target with its current state and 24h uptime.
func (s *PostgresStore) ListTargets(ctx context.Context) ([]monitor.Target, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+targetColumns+` FROM targets t ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []monitor.Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecordResult records one check and advances the target's state
// machine, writing an event on a transition — all in one transaction,
// with the target row locked so concurrent checks of the same target
// cannot interleave the read-modify-write.
func (s *PostgresStore) RecordResult(ctx context.Context, targetID int64, r monitor.Result) (*monitor.Event, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		INSERT INTO checks (target_id, checked_at, ok, status_code, latency_ms, error)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		targetID, r.At, r.OK, r.StatusCode, r.LatencyMs, r.Error); err != nil {
		return nil, fmt.Errorf("inserting check: %w", err)
	}

	var state monitor.State
	var consec int
	if err := tx.QueryRow(ctx, `
		SELECT state, consecutive_failures FROM targets WHERE id = $1 FOR UPDATE`,
		targetID).Scan(&state, &consec); err != nil {
		return nil, fmt.Errorf("reading target state: %w", err)
	}

	newState, newConsec, changed := monitor.Advance(state, consec, r.OK)
	if _, err := tx.Exec(ctx, `
		UPDATE targets
		   SET state = $2, consecutive_failures = $3, last_check_at = $4,
		       last_ok = $5, last_status_code = $6, last_latency_ms = $7,
		       last_error = $8
		 WHERE id = $1`,
		targetID, newState, newConsec, r.At, r.OK, r.StatusCode, r.LatencyMs, r.Error); err != nil {
		return nil, fmt.Errorf("updating target: %w", err)
	}

	var ev *monitor.Event
	if changed {
		detail := detailFor(r)
		var id int64
		var at time.Time
		if err := tx.QueryRow(ctx, `
			INSERT INTO events (target_id, type, from_state, to_state, detail)
			VALUES ($1, $2, $3, $4, $5) RETURNING id, at`,
			targetID, monitor.EventHealth, string(state), string(newState), detail).Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("inserting event: %w", err)
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM targets WHERE id = $1`, targetID).Scan(&name); err != nil {
			return nil, fmt.Errorf("reading target name: %w", err)
		}
		ev = &monitor.Event{ID: id, TargetID: targetID, Target: name, Type: monitor.EventHealth,
			FromState: string(state), ToState: string(newState), At: at, Detail: detail}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing: %w", err)
	}
	return ev, nil
}

func detailFor(r monitor.Result) string {
	if r.OK {
		return fmt.Sprintf("health check ok (HTTP %d, %d ms)", r.StatusCode, r.LatencyMs)
	}
	if r.Error != "" {
		return fmt.Sprintf("health check failed: %s", r.Error)
	}
	return fmt.Sprintf("health check failed (HTTP %d, %d ms)", r.StatusCode, r.LatencyMs)
}

// insertEvent writes one event row inside tx and returns it with the
// target's name filled in.
func insertEvent(ctx context.Context, tx pgx.Tx, targetID int64, evType, from, to, detail string) (*monitor.Event, error) {
	var id int64
	var at time.Time
	if err := tx.QueryRow(ctx, `
		INSERT INTO events (target_id, type, from_state, to_state, detail)
		VALUES ($1, $2, $3, $4, $5) RETURNING id, at`,
		targetID, evType, from, to, detail).Scan(&id, &at); err != nil {
		return nil, fmt.Errorf("inserting event: %w", err)
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM targets WHERE id = $1`, targetID).Scan(&name); err != nil {
		return nil, fmt.Errorf("reading target name: %w", err)
	}
	return &monitor.Event{ID: id, TargetID: targetID, Target: name, Type: evType,
		FromState: from, ToState: to, At: at, Detail: detail}, nil
}

// RecordCertResult records one certificate observation in a
// transaction with the target row locked. The observation always
// lands in cert_checks and refreshes the target's cert fields; an
// event is written only when the observation's alert level exceeds
// the target's recorded high-water mark (cert_alert_level), so
// entering the <=14d zone events once, entering <=7d events again,
// and expiry events once more. A better zone silently lowers the
// mark, so a renewed-then-expiring-again certificate events again.
// A failed read (r.Err) records the attempt and changes nothing.
func (s *PostgresStore) RecordCertResult(ctx context.Context, targetID int64, r monitor.CertResult) (*monitor.Event, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if r.Err != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO cert_checks (target_id, checked_at, error) VALUES ($1, $2, $3)`,
			targetID, r.At, r.Err); err != nil {
			return nil, fmt.Errorf("inserting cert check: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE targets SET cert_checked_at = $2 WHERE id = $1`,
			targetID, r.At); err != nil {
			return nil, fmt.Errorf("updating target: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("committing: %w", err)
		}
		return nil, nil
	}

	zone := monitor.CertZone(r.At, r.NotAfter)
	days := monitor.CertDaysLeft(r.At, r.NotAfter)
	if _, err := tx.Exec(ctx, `
		INSERT INTO cert_checks (target_id, checked_at, not_after, days_left)
		VALUES ($1, $2, $3, $4)`,
		targetID, r.At, r.NotAfter, days); err != nil {
		return nil, fmt.Errorf("inserting cert check: %w", err)
	}

	var prevZone monitor.CertState
	var prevLevel int
	if err := tx.QueryRow(ctx, `
		SELECT cert_state, cert_alert_level FROM targets WHERE id = $1 FOR UPDATE`,
		targetID).Scan(&prevZone, &prevLevel); err != nil {
		return nil, fmt.Errorf("reading target cert state: %w", err)
	}

	level := zone.AlertLevel()
	newLevel := prevLevel
	var ev *monitor.Event
	if level > prevLevel {
		newLevel = level
		from := string(prevZone)
		if from == "" {
			from = string(monitor.CertOK)
		}
		var err error
		ev, err = insertEvent(ctx, tx, targetID, zone.EventType(), from, string(zone), certDetail(zone, days, r.NotAfter))
		if err != nil {
			return nil, err
		}
	} else if level < prevLevel {
		newLevel = level // renewal: silently re-arm the thresholds
	}

	if _, err := tx.Exec(ctx, `
		UPDATE targets
		   SET cert_state = $2, cert_days_left = $3, cert_not_after = $4,
		       cert_checked_at = $5, cert_alert_level = $6
		 WHERE id = $1`,
		targetID, zone, days, r.NotAfter, r.At, newLevel); err != nil {
		return nil, fmt.Errorf("updating target: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing: %w", err)
	}
	return ev, nil
}

func certDetail(zone monitor.CertState, days int, notAfter time.Time) string {
	when := notAfter.UTC().Format("2006-01-02")
	if zone == monitor.CertExpired {
		return fmt.Sprintf("TLS certificate expired on %s", when)
	}
	return fmt.Sprintf("TLS certificate expires in %d days (%s)", days, when)
}

// RecordFreshnessResult records one freshness observation in a
// transaction with the target row locked. Staleness is judged from
// the newest backup timestamp known — this observation's when the
// fetch succeeded, otherwise the previously recorded one — so a
// freshness endpoint that dies cannot hide a backup that then ages
// past its threshold. A target whose backup has never been observed
// at all is STALE: watchpost cannot prove any backup exists. An
// event is written on every FRESH/STALE transition, both ways.
func (s *PostgresStore) RecordFreshnessResult(ctx context.Context, targetID int64, r monitor.FreshnessResult) (*monitor.Event, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var prevState monitor.FreshState
	var prevLast *time.Time
	var maxAgeSeconds int
	if err := tx.QueryRow(ctx, `
		SELECT fresh_state, last_backup_at, fresh_max_age_seconds
		  FROM targets WHERE id = $1 FOR UPDATE`,
		targetID).Scan(&prevState, &prevLast, &maxAgeSeconds); err != nil {
		return nil, fmt.Errorf("reading target freshness state: %w", err)
	}
	if maxAgeSeconds <= 0 {
		maxAgeSeconds = monitor.DefaultFreshMaxAgeSeconds
	}
	maxAge := time.Duration(maxAgeSeconds) * time.Second

	last := prevLast
	if r.LastBackupAt != nil {
		last = r.LastBackupAt
	}
	var newState monitor.FreshState
	var age time.Duration
	var ageSeconds *int64
	if last == nil {
		newState = monitor.FreshStale
	} else {
		var stale bool
		age, stale = monitor.AssessFreshness(r.At, *last, maxAge)
		secs := int64(age / time.Second)
		ageSeconds = &secs
		if stale {
			newState = monitor.FreshStale
		} else {
			newState = monitor.FreshFresh
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO freshness_checks (target_id, checked_at, last_backup_at, age_seconds, stale, error)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		targetID, r.At, r.LastBackupAt, ageSeconds, newState == monitor.FreshStale, r.Err); err != nil {
		return nil, fmt.Errorf("inserting freshness check: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE targets
		   SET fresh_state = $2, last_backup_at = $3, fresh_checked_at = $4,
		       fresh_error = $5
		 WHERE id = $1`,
		targetID, newState, last, r.At, r.Err); err != nil {
		return nil, fmt.Errorf("updating target: %w", err)
	}

	var ev *monitor.Event
	if newState != prevState {
		from := string(prevState)
		if from == "" {
			from = string(monitor.FreshUnknown)
		}
		evType := monitor.EventBackupFresh
		if newState == monitor.FreshStale {
			evType = monitor.EventBackupStale
		}
		ev, err = insertEvent(ctx, tx, targetID, evType, from, string(newState),
			freshDetail(newState, last, age, maxAge, r.Err))
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing: %w", err)
	}
	return ev, nil
}

func freshDetail(state monitor.FreshState, last *time.Time, age, maxAge time.Duration, fetchErr string) string {
	var detail string
	switch {
	case last == nil && fetchErr != "":
		detail = fmt.Sprintf("no backup ever observed; freshness check failed: %s", fetchErr)
	case last == nil:
		detail = "no backup ever observed"
	case state == monitor.FreshStale:
		detail = fmt.Sprintf("last backup %s ago, over the %s limit", monitor.FormatAge(age), monitor.FormatAge(maxAge))
	default:
		detail = fmt.Sprintf("last backup %s ago, within the %s limit", monitor.FormatAge(age), monitor.FormatAge(maxAge))
	}
	if fetchErr != "" && last != nil {
		detail += fmt.Sprintf("; freshness check failing: %s", fetchErr)
	}
	return detail
}

// LatestEvents returns the most recent state transitions, newest
// first, each carrying the outcome of its latest alert attempt
// (stage 3) — "" when no attempt was recorded for the event.
func (s *PostgresStore) LatestEvents(ctx context.Context, limit int) ([]monitor.Event, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT e.id, e.target_id, t.name, e.type, e.from_state, e.to_state, e.at, e.detail,
		       CASE
		           WHEN a.id IS NULL THEN ''
		           WHEN a.ok THEN $2
		           WHEN a.error = $3 THEN $4
		           ELSE $5
		       END
		  FROM events e JOIN targets t ON t.id = e.target_id
		  LEFT JOIN LATERAL (
		      SELECT a2.id, a2.ok, a2.error FROM alerts a2
		       WHERE a2.event_id = e.id
		       ORDER BY a2.id DESC LIMIT 1
		  ) a ON true
		 ORDER BY e.at DESC, e.id DESC LIMIT $1`,
		limit, monitor.AlertSent, monitor.ErrNtfyNotConfigured,
		monitor.AlertNotConfigured, monitor.AlertFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []monitor.Event
	for rows.Next() {
		var e monitor.Event
		if err := rows.Scan(&e.ID, &e.TargetID, &e.Target, &e.Type, &e.FromState, &e.ToState, &e.At, &e.Detail, &e.AlertStatus); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
