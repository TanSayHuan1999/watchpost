// Package monitor is watchpost's checker core: the per-target state
// machine and the polling loop that feeds it.
//
// The state machine is deliberately conservative. The failures this
// tool exists to catch are silent and long-lived (a backup that never
// ran, a service wiped days ago), so one blip must not cry wolf:
//
//	UNKNOWN -> UP    on the first successful check
//	UP      -> DOWN  only after FailureThreshold consecutive failures
//	UNKNOWN -> DOWN  after FailureThreshold consecutive failures
//	DOWN    -> UP    on the first successful check
//
// Every check is recorded; only transitions produce events.
package monitor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// State is a target's current health state.
type State string

const (
	StateUnknown State = "UNKNOWN"
	StateUp      State = "UP"
	StateDown    State = "DOWN"
)

// FailureThreshold is the number of consecutive failed checks required
// before a target is marked DOWN.
const FailureThreshold = 2

// DefaultInterval is the poll interval used when a target's configured
// interval is not positive.
const DefaultInterval = 60 * time.Second

// Advance applies one check result to (state, consecutiveFailures) and
// returns the new values plus whether the state changed. It is a pure
// function: the store calls it inside the recording transaction, and
// the unit tests exercise it directly.
func Advance(state State, consecFails int, ok bool) (State, int, bool) {
	if ok {
		return StateUp, 0, state != StateUp
	}
	consecFails++
	if state != StateDown && consecFails >= FailureThreshold {
		return StateDown, consecFails, true
	}
	return state, consecFails, false
}

// Target is one watched service and its current state.
type Target struct {
	ID                  int64      `json:"id"`
	Name                string     `json:"name"`
	HealthURL           string     `json:"health_url"`
	IntervalSeconds     int        `json:"interval_seconds"`
	State               State      `json:"state"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	LastCheckAt         *time.Time `json:"last_check_at"`
	LastOK              *bool      `json:"last_ok"`
	LastStatusCode      int        `json:"last_status_code"`
	LastLatencyMs       int        `json:"last_latency_ms"`
	LastError           string     `json:"last_error"`
	// Uptime24hPct is the percentage of successful checks in the last
	// 24 hours, or nil when the target has no checks in that window.
	Uptime24hPct *float64 `json:"uptime_24h_pct"`

	// Freshness configuration (stage 2), seeded from TARGETS. Both
	// are zero when the target declares no freshness check.
	FreshURL           string `json:"fresh_url,omitempty"`
	FreshMaxAgeSeconds int    `json:"fresh_max_age_seconds,omitempty"`
	// FreshState is the latest freshness verdict: "" before the
	// first freshness check, then FRESH or STALE.
	FreshState     FreshState `json:"fresh_state"`
	LastBackupAt   *time.Time `json:"last_backup_at"`
	FreshCheckedAt *time.Time `json:"fresh_checked_at"`
	FreshError     string     `json:"fresh_error"`

	// CertState is the latest TLS verdict: "" for non-HTTPS targets
	// and before the first cert check, then OK, EXPIRING (<=14d),
	// CRITICAL (<=7d) or EXPIRED. CertDaysLeft is nil whenever
	// CertState is "".
	CertState     CertState  `json:"cert_state"`
	CertDaysLeft  *int       `json:"cert_days_left"`
	CertNotAfter  *time.Time `json:"cert_not_after"`
	CertCheckedAt *time.Time `json:"cert_checked_at"`

	// Version configuration (stage 3), seeded from TARGETS. Both
	// are empty when the target declares no version check.
	VersionURL  string `json:"version_url,omitempty"`
	VersionRepo string `json:"version_repo,omitempty"`
	// DeployedSHA/HeadSHA are the two commits from the latest
	// successful version poll (either may be short — the deployed
	// one often is). VersionState is "" before the first poll, then
	// CURRENT, BEHIND or UNKNOWN.
	DeployedSHA      string       `json:"deployed_sha,omitempty"`
	HeadSHA          string       `json:"head_sha,omitempty"`
	VersionState     VersionState `json:"version_state"`
	VersionCheckedAt *time.Time   `json:"version_checked_at"`
}

// Result is the outcome of one health check.
type Result struct {
	At         time.Time
	OK         bool
	StatusCode int
	LatencyMs  int
	Error      string
}

// Event types recorded in the events table. Health is the stage-1
// state transition; the rest arrive with the stage-2 and stage-3
// check types.
const (
	EventHealth         = "health"
	EventCertExpiring   = "cert_expiring"
	EventCertExpired    = "cert_expired"
	EventBackupStale    = "backup_stale"
	EventBackupFresh    = "backup_fresh"
	EventVersionDrift   = "version_drift"
	EventVersionCurrent = "version_current"
)

// Event is one recorded transition or alert. FromState/ToState are
// plain strings because four vocabularies share them: health
// states (UNKNOWN/UP/DOWN) for health events, cert zones
// (OK/EXPIRING/CRITICAL/EXPIRED) for cert events, freshness states
// (UNKNOWN/FRESH/STALE) for backup events, version states
// (UNKNOWN/CURRENT/BEHIND) for version events. Type says which.
type Event struct {
	ID        int64     `json:"id"`
	TargetID  int64     `json:"target_id"`
	Target    string    `json:"target"`
	Type      string    `json:"type"`
	FromState string    `json:"from_state"`
	ToState   string    `json:"to_state"`
	At        time.Time `json:"at"`
	Detail    string    `json:"detail"`
	// AlertStatus is the outcome of the latest alert attempt for
	// this event (stage 3): AlertSent, AlertFailed or
	// AlertNotConfigured, or "" when no attempt was recorded (the
	// event was not alert-worthy, or alerting never saw it).
	AlertStatus string `json:"alert_status,omitempty"`
}

// Store is the persistence the checker and the HTTP surface need.
// RecordResult must apply Advance atomically with the check insert,
// so a crash can never leave a check recorded but the state stale.
type Store interface {
	SeedTargets(ctx context.Context, seeds []Target) error
	ListTargets(ctx context.Context) ([]Target, error)
	// RecordResult stores the check, advances the state machine and,
	// on a transition, writes the event. It returns the event, or nil
	// when the state did not change.
	RecordResult(ctx context.Context, targetID int64, r Result) (*Event, error)
	// RecordCertResult stores one cert observation and updates the
	// target's cert fields. It returns an event only when the
	// observation enters a worse alert zone than any before it
	// (crossing into <=14d, then <=7d, then expired) — repeated
	// observations inside one zone return nil.
	RecordCertResult(ctx context.Context, targetID int64, r CertResult) (*Event, error)
	// RecordFreshnessResult stores one freshness observation and
	// updates the target's freshness fields. It returns an event on
	// a FRESH/STALE transition, nil when the verdict is unchanged.
	RecordFreshnessResult(ctx context.Context, targetID int64, r FreshnessResult) (*Event, error)
	// RecordVersionResult stores one version observation and
	// updates the target's version fields. It returns an event only
	// on entering BEHIND (version_drift) or returning from BEHIND
	// to CURRENT (version_current); repeated polls in the same
	// verdict, and polls that could not fetch (UNKNOWN), return nil.
	RecordVersionResult(ctx context.Context, targetID int64, r VersionResult) (*Event, error)
	LatestEvents(ctx context.Context, limit int) ([]Event, error)
}

// Checker polls targets and records results. The zero value is usable
// except Store must be set.
type Checker struct {
	Store  Store
	Client *http.Client // nil means a default client with a 10s timeout
	Logf   func(format string, args ...any)

	// CertInterval and FreshnessInterval override the per-target
	// stage-2 poll intervals (hourly / 10 minutes) when positive —
	// production leaves them zero; tests drive the Once methods
	// directly instead.
	CertInterval      time.Duration
	FreshnessInterval time.Duration

	// VersionInterval overrides the per-target stage-3 poll
	// interval (30 minutes) when positive, same deal as above.
	VersionInterval time.Duration

	// GitHubAPIBase and GitHubToken configure the version check's
	// GitHub calls; empty base means DefaultGitHubAPIBase, empty
	// token means unauthenticated.
	GitHubAPIBase string
	GitHubToken   string

	// Alerter, when set, is handed every event the checker records,
	// immediately after recording. Nil means events are only logged.
	Alerter *Dispatcher

	// CertExpiry fetches a target's certificate expiry; nil means
	// FetchCertExpiry (a real TLS handshake). Tests substitute a fake
	// when they do not want a live TLS server.
	CertExpiry func(ctx context.Context, healthURL string) (time.Time, error)
	// LastBackup fetches a freshness URL's last-backup timestamp;
	// nil means FetchLastBackup over the checker's HTTP client.
	LastBackup func(ctx context.Context, freshURL string) (time.Time, error)
	// DeployedCommit fetches a version URL's reported commit; nil
	// means FetchDeployedCommit over the checker's HTTP client.
	DeployedCommit func(ctx context.Context, versionURL string) (string, error)
	// HeadCommit fetches a repo's main head commit; nil means
	// FetchHeadCommit against GitHubAPIBase/GitHubToken.
	HeadCommit func(ctx context.Context, repo string) (string, error)
}

func (c *Checker) httpClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Checker) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// dispatch hands a freshly recorded event to the alerter, if one is
// wired. Alerting runs after the event is safely stored and never
// feeds back into checking.
func (c *Checker) dispatch(ctx context.Context, ev *Event) {
	if c.Alerter != nil {
		c.Alerter.Dispatch(ctx, ev)
	}
}

// CheckOnce performs one health check of t right now and records it.
// A check succeeds only on HTTP 200; any other status, or a transport
// error, is a failure. It returns the recorded result; a non-nil error
// means the result could not be recorded (the check itself failing is
// not an error — it is data).
func (c *Checker) CheckOnce(ctx context.Context, t Target) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.HealthURL, nil)
	if err != nil {
		return Result{}, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("User-Agent", "watchpost/0.1 (+health check)")

	start := time.Now()
	resp, err := c.httpClient().Do(req)
	res := Result{At: start, LatencyMs: int(time.Since(start) / time.Millisecond)}
	if err != nil {
		res.Error = err.Error()
	} else {
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		res.StatusCode = resp.StatusCode
		res.OK = resp.StatusCode == http.StatusOK
		res.LatencyMs = int(time.Since(start) / time.Millisecond)
	}

	ev, err := c.Store.RecordResult(ctx, t.ID, res)
	if err != nil {
		return res, fmt.Errorf("recording result: %w", err)
	}
	if ev != nil {
		c.logf("watchpost: %s %s -> %s (%s)", t.Name, ev.FromState, ev.ToState, ev.Detail)
		c.dispatch(ctx, ev)
	}
	return res, nil
}

// Run polls every registered target on its own interval until ctx is
// cancelled. Each target is checked immediately, then on its ticker.
func (c *Checker) Run(ctx context.Context) error {
	targets, err := c.Store.ListTargets(ctx)
	if err != nil {
		return fmt.Errorf("listing targets: %w", err)
	}
	for _, t := range targets {
		go c.loop(ctx, t)
		if IsHTTPS(t.HealthURL) {
			go c.certLoop(ctx, t)
		}
		if t.FreshURL != "" {
			go c.freshLoop(ctx, t)
		}
		if t.VersionURL != "" && t.VersionRepo != "" {
			go c.versionLoop(ctx, t)
		}
	}
	<-ctx.Done()
	return nil
}

func (c *Checker) loop(ctx context.Context, t Target) {
	interval := time.Duration(t.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = DefaultInterval
	}
	c.check(ctx, t)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.check(ctx, t)
		}
	}
}

func (c *Checker) check(ctx context.Context, t Target) {
	if _, err := c.CheckOnce(ctx, t); err != nil {
		c.logf("watchpost: checking %s: %v", t.Name, err)
	}
}
