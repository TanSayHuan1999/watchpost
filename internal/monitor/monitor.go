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
}

// Result is the outcome of one health check.
type Result struct {
	At         time.Time
	OK         bool
	StatusCode int
	LatencyMs  int
	Error      string
}

// Event is one state transition.
type Event struct {
	ID        int64     `json:"id"`
	TargetID  int64     `json:"target_id"`
	Target    string    `json:"target"`
	FromState State     `json:"from_state"`
	ToState   State     `json:"to_state"`
	At        time.Time `json:"at"`
	Detail    string    `json:"detail"`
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
	LatestEvents(ctx context.Context, limit int) ([]Event, error)
}

// Checker polls targets and records results. The zero value is usable
// except Store must be set.
type Checker struct {
	Store  Store
	Client *http.Client // nil means a default client with a 10s timeout
	Logf   func(format string, args ...any)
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
