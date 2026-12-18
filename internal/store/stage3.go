package store

import (
	"context"
	"fmt"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
)

// RecordVersionResult records one version observation in a
// transaction with the target row locked. Every poll lands in
// version_checks. The target row's shas advance only on a poll that
// actually fetched both commits; a failed poll flips the verdict
// to UNKNOWN and leaves the last known shas in place. Events fire
// on exactly two transitions: entering BEHIND (version_drift) and
// returning from BEHIND to CURRENT (version_current). Repeated
// polls while BEHIND, a first poll that lands CURRENT, and any
// UNKNOWN poll stay silent.
func (s *PostgresStore) RecordVersionResult(ctx context.Context, targetID int64, r monitor.VersionResult) (*monitor.Event, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	state := monitor.CompareVersions(r.DeployedSHA, r.HeadSHA)
	if r.Err != "" {
		state = monitor.VersionUnknown
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO version_checks (target_id, checked_at, deployed_sha, head_sha, state, error)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		targetID, r.At, r.DeployedSHA, r.HeadSHA, string(state), r.Err); err != nil {
		return nil, fmt.Errorf("inserting version check: %w", err)
	}

	var prevState monitor.VersionState
	var repo string
	if err := tx.QueryRow(ctx, `
		SELECT version_state, version_repo FROM targets WHERE id = $1 FOR UPDATE`,
		targetID).Scan(&prevState, &repo); err != nil {
		return nil, fmt.Errorf("reading target version state: %w", err)
	}

	if state == monitor.VersionUnknown {
		// The comparison never happened (a fetch failed): keep the
		// last known shas, only the verdict and the poll time move.
		if _, err := tx.Exec(ctx, `
			UPDATE targets SET version_state = $2, version_checked_at = $3 WHERE id = $1`,
			targetID, state, r.At); err != nil {
			return nil, fmt.Errorf("updating target: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE targets
			   SET deployed_sha = $2, head_sha = $3, version_state = $4,
			       version_checked_at = $5
			 WHERE id = $1`,
			targetID, r.DeployedSHA, r.HeadSHA, state, r.At); err != nil {
			return nil, fmt.Errorf("updating target: %w", err)
		}
	}

	var ev *monitor.Event
	switch {
	case state == monitor.VersionBehind && prevState != monitor.VersionBehind:
		from := string(prevState)
		if from == "" {
			from = string(monitor.VersionUnknown)
		}
		ev, err = insertEvent(ctx, tx, targetID, monitor.EventVersionDrift, from, string(state),
			versionDriftDetail(r, repo))
		if err != nil {
			return nil, err
		}
	case state == monitor.VersionCurrent && prevState == monitor.VersionBehind:
		ev, err = insertEvent(ctx, tx, targetID, monitor.EventVersionCurrent,
			string(monitor.VersionBehind), string(state), versionCurrentDetail(r, repo))
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing: %w", err)
	}
	return ev, nil
}

func versionDriftDetail(r monitor.VersionResult, repo string) string {
	return fmt.Sprintf("deployed %s is behind main %s (%s)",
		monitor.ShortSHA(r.DeployedSHA), monitor.ShortSHA(r.HeadSHA), repo)
}

func versionCurrentDetail(r monitor.VersionResult, repo string) string {
	return fmt.Sprintf("deployed %s matches main (%s)",
		monitor.ShortSHA(r.DeployedSHA), repo)
}

// RecordAlert records one alert attempt for an event. It implements
// monitor.AlertRecorder. Every alert-worthy event gets exactly one
// call per dispatch — sent, failed, or 'ntfy not configured' — so
// the absence of a row always means the event was never dispatched.
func (s *PostgresStore) RecordAlert(ctx context.Context, eventID int64, channel string, ok bool, errText string) error {
	if _, err := s.Pool.Exec(ctx, `
		INSERT INTO alerts (event_id, channel, ok, error) VALUES ($1, $2, $3, $4)`,
		eventID, channel, ok, errText); err != nil {
		return fmt.Errorf("inserting alert: %w", err)
	}
	return nil
}
