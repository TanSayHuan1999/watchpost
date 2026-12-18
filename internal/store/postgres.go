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

// SeedTargets inserts the configured targets, refreshing the health URL
// of any that already exist. New targets start UNKNOWN with the default
// 60s interval.
func (s *PostgresStore) SeedTargets(ctx context.Context, seeds []monitor.Target) error {
	for _, t := range seeds {
		if _, err := s.Pool.Exec(ctx, `
			INSERT INTO targets (name, health_url) VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET health_url = EXCLUDED.health_url`,
			t.Name, t.HealthURL); err != nil {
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
	  WHERE c.target_id = t.id AND c.checked_at > now() - interval '24 hours')`

func scanTarget(row pgx.Row) (monitor.Target, error) {
	var t monitor.Target
	err := row.Scan(&t.ID, &t.Name, &t.HealthURL, &t.IntervalSeconds, &t.State,
		&t.ConsecutiveFailures, &t.LastCheckAt, &t.LastOK,
		&t.LastStatusCode, &t.LastLatencyMs, &t.LastError, &t.Uptime24hPct)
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
			INSERT INTO events (target_id, from_state, to_state, detail)
			VALUES ($1, $2, $3, $4) RETURNING id, at`,
			targetID, state, newState, detail).Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("inserting event: %w", err)
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM targets WHERE id = $1`, targetID).Scan(&name); err != nil {
			return nil, fmt.Errorf("reading target name: %w", err)
		}
		ev = &monitor.Event{ID: id, TargetID: targetID, Target: name,
			FromState: state, ToState: newState, At: at, Detail: detail}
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

// LatestEvents returns the most recent state transitions, newest first.
func (s *PostgresStore) LatestEvents(ctx context.Context, limit int) ([]monitor.Event, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT e.id, e.target_id, t.name, e.from_state, e.to_state, e.at, e.detail
		  FROM events e JOIN targets t ON t.id = e.target_id
		 ORDER BY e.at DESC, e.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []monitor.Event
	for rows.Next() {
		var e monitor.Event
		if err := rows.Scan(&e.ID, &e.TargetID, &e.Target, &e.FromState, &e.ToState, &e.At, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
