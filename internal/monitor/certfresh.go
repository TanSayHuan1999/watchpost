package monitor

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Stage 2 adds two check types beside the health poll. Both feed the
// same targets/events machinery as health, but on their own clocks:
// certificates change slowly (hourly is plenty) and backups are
// nightly (every 10 minutes catches a missed one within the hour).

// CertState is a target's TLS verdict zone.
type CertState string

const (
	CertOK       CertState = "OK"
	CertExpiring CertState = "EXPIRING" // <= CertWarnDays left
	CertCritical CertState = "CRITICAL" // <= CertCriticalDays left
	CertExpired  CertState = "EXPIRED"
)

// Cert alert thresholds, in whole days left.
const (
	CertWarnDays     = 14
	CertCriticalDays = 7
)

// DefaultCertInterval is how often each HTTPS target's certificate
// is re-read.
const DefaultCertInterval = time.Hour

// CertDaysLeft returns the whole days from now until notAfter.
// Truncation is deliberate: 10 days 23 hours left is "10 days", and
// an hour past expiry is 0, not -1 — the EXPIRED zone, computed from
// the timestamps themselves, carries the past-expiry signal.
func CertDaysLeft(now, notAfter time.Time) int {
	return int(notAfter.Sub(now) / (24 * time.Hour))
}

// CertZone classifies a certificate by its expiry relative to now.
func CertZone(now, notAfter time.Time) CertState {
	if !notAfter.After(now) {
		return CertExpired
	}
	switch d := CertDaysLeft(now, notAfter); {
	case d <= CertCriticalDays:
		return CertCritical
	case d <= CertWarnDays:
		return CertExpiring
	default:
		return CertOK
	}
}

// AlertLevel ranks cert zones by how badly they need attention:
// OK 0, EXPIRING 1, CRITICAL 2, EXPIRED 3. A cert event fires when
// an observation's level exceeds every level seen before (the store
// tracks the high-water mark per target), so each threshold crossing
// events exactly once and hourly re-checks inside a zone stay quiet.
func (z CertState) AlertLevel() int {
	switch z {
	case CertExpiring:
		return 1
	case CertCritical:
		return 2
	case CertExpired:
		return 3
	default:
		return 0
	}
}

// EventType is the events-table type for entering this zone, or ""
// for zones that never event (OK — a renewal just resets the
// high-water mark silently).
func (z CertState) EventType() string {
	switch z {
	case CertExpiring, CertCritical:
		return EventCertExpiring
	case CertExpired:
		return EventCertExpired
	default:
		return ""
	}
}

// FreshState is a target's backup-freshness verdict.
type FreshState string

const (
	FreshUnknown FreshState = "UNKNOWN" // configured, never observed
	FreshFresh   FreshState = "FRESH"
	FreshStale   FreshState = "STALE"
)

// DefaultFreshnessInterval is how often each freshness URL is polled.
const DefaultFreshnessInterval = 10 * time.Minute

// DefaultFreshMaxAgeSeconds is the freshness threshold applied when
// a target declares fresh= without max_age= (26h: a nightly backup
// may run up to 2h late before it counts as missed).
const DefaultFreshMaxAgeSeconds = 26 * 3600

// AssessFreshness returns the age of the last backup at now and
// whether it is stale: strictly older than maxAge (exactly maxAge is
// still fresh — the threshold is a deadline, not a target). A
// timestamp in the future (clock skew between the two machines)
// clamps to age 0 and counts as fresh.
func AssessFreshness(now, lastBackup time.Time, maxAge time.Duration) (age time.Duration, stale bool) {
	age = now.Sub(lastBackup)
	if age < 0 {
		age = 0
	}
	return age, age > maxAge
}

// FormatAge renders a duration the way the dashboard and event
// details speak: "2d3h", "3h12m", "45m", "30s".
func FormatAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh%dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
}

// IsHTTPS reports whether a health URL is an HTTPS URL and therefore
// has a certificate worth watching.
func IsHTTPS(rawURL string) bool {
	return strings.HasPrefix(rawURL, "https://")
}

// CertResult is one certificate observation. Err is set when the
// certificate could not be read at all; the observation is still
// recorded (with the error), it just changes no state.
type CertResult struct {
	At       time.Time
	NotAfter time.Time
	Err      string
}

// FreshnessResult is one freshness observation. LastBackupAt is nil
// when the freshness URL could not be read (Err says why); the store
// then judges staleness from the last timestamp it did see.
type FreshnessResult struct {
	At           time.Time
	LastBackupAt *time.Time
	Err          string
}

// FetchCertExpiry performs a TLS handshake with the health URL's
// host and returns the leaf certificate's NotAfter. The chain is
// deliberately not verified (InsecureSkipVerify): this reads the
// expiry date the server presents, nothing more — a broken chain is
// the health check's failure to report, and refusing to read the
// date would hide exactly the expiring-cert case watchpost exists
// to catch.
func FetchCertExpiry(ctx context.Context, healthURL string) (time.Time, error) {
	u, err := url.Parse(healthURL)
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing health URL: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return time.Time{}, fmt.Errorf("health URL %q has no host", healthURL)
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{
			ServerName:         host,
			InsecureSkipVerify: true, // expiry reading only — see doc comment
		},
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	tlsConn, ok := conn.(*tls.Conn)
	if !ok {
		return time.Time{}, fmt.Errorf("connection to %s is not TLS", u.Host)
	}
	peers := tlsConn.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return time.Time{}, fmt.Errorf("server at %s presented no certificate", u.Host)
	}
	return peers[0].NotAfter, nil
}

// freshnessResponse is the freshness contract: the freshness URL
// returns JSON {"last_backup_at": "<RFC3339 timestamp>"} — the time
// the target's last successful backup completed.
type freshnessResponse struct {
	LastBackupAt time.Time `json:"last_backup_at"`
}

// FetchLastBackup reads one freshness URL per the contract above.
// A non-200 status, malformed JSON or a zero timestamp is an error:
// watchpost cannot prove freshness from any of them.
func FetchLastBackup(ctx context.Context, client *http.Client, freshURL string) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, freshURL, nil)
	if err != nil {
		return time.Time{}, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("User-Agent", "watchpost/0.2 (+freshness check)")
	resp, err := client.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return time.Time{}, fmt.Errorf("freshness URL returned HTTP %d", resp.StatusCode)
	}
	var body freshnessResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return time.Time{}, fmt.Errorf("decoding freshness response: %w", err)
	}
	if body.LastBackupAt.IsZero() {
		return time.Time{}, fmt.Errorf("freshness response has no last_backup_at")
	}
	return body.LastBackupAt, nil
}

func (c *Checker) certExpiry(ctx context.Context, healthURL string) (time.Time, error) {
	if c.CertExpiry != nil {
		return c.CertExpiry(ctx, healthURL)
	}
	return FetchCertExpiry(ctx, healthURL)
}

func (c *Checker) lastBackup(ctx context.Context, freshURL string) (time.Time, error) {
	if c.LastBackup != nil {
		return c.LastBackup(ctx, freshURL)
	}
	return FetchLastBackup(ctx, c.httpClient(), freshURL)
}

// CheckCertOnce reads t's certificate expiry right now and records
// it. It returns the recorded observation; a non-nil error means the
// observation could not be recorded (failing to read the cert is not
// an error — it is data, carried in CertResult.Err).
func (c *Checker) CheckCertOnce(ctx context.Context, t Target) (CertResult, error) {
	res := CertResult{At: time.Now()}
	notAfter, err := c.certExpiry(ctx, t.HealthURL)
	if err != nil {
		res.Err = err.Error()
	} else {
		res.NotAfter = notAfter
	}
	ev, err := c.Store.RecordCertResult(ctx, t.ID, res)
	if err != nil {
		return res, fmt.Errorf("recording cert result: %w", err)
	}
	if ev != nil {
		c.logf("watchpost: %s %s (%s)", t.Name, ev.Type, ev.Detail)
		c.dispatch(ctx, ev)
	}
	return res, nil
}

// CheckFreshnessOnce polls t's freshness URL right now and records
// the verdict, with the same error contract as CheckCertOnce.
func (c *Checker) CheckFreshnessOnce(ctx context.Context, t Target) (FreshnessResult, error) {
	res := FreshnessResult{At: time.Now()}
	last, err := c.lastBackup(ctx, t.FreshURL)
	if err != nil {
		res.Err = err.Error()
	} else {
		res.LastBackupAt = &last
	}
	ev, err := c.Store.RecordFreshnessResult(ctx, t.ID, res)
	if err != nil {
		return res, fmt.Errorf("recording freshness result: %w", err)
	}
	if ev != nil {
		c.logf("watchpost: %s %s (%s)", t.Name, ev.Type, ev.Detail)
		c.dispatch(ctx, ev)
	}
	return res, nil
}

func (c *Checker) certLoop(ctx context.Context, t Target) {
	interval := c.CertInterval
	if interval <= 0 {
		interval = DefaultCertInterval
	}
	c.certCheck(ctx, t)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.certCheck(ctx, t)
		}
	}
}

func (c *Checker) certCheck(ctx context.Context, t Target) {
	if _, err := c.CheckCertOnce(ctx, t); err != nil {
		c.logf("watchpost: cert check %s: %v", t.Name, err)
	}
}

func (c *Checker) freshLoop(ctx context.Context, t Target) {
	interval := c.FreshnessInterval
	if interval <= 0 {
		interval = DefaultFreshnessInterval
	}
	c.freshCheck(ctx, t)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.freshCheck(ctx, t)
		}
	}
}

func (c *Checker) freshCheck(ctx context.Context, t Target) {
	if _, err := c.CheckFreshnessOnce(ctx, t); err != nil {
		c.logf("watchpost: freshness check %s: %v", t.Name, err)
	}
}

// OverallStatus reduces a target's verdicts to the one badge the
// dashboard leads with: the worst component wins, so the badge
// never says UP while a part of the target is broken. Severity is
// 0 (fine), 1 (unknown), 2 (warning) or 3 (bad); ties break health
// first, then freshness, then cert, then version — the order a
// human would triage them. Unconfigured or not-yet-checked
// components contribute nothing. Version drift (stage 3) is a
// warning, never an outage: a target running old code is still up,
// so BEHIND sits at severity 2 with the lowest tie priority.
func (t Target) OverallStatus() (label string, severity int) {
	type candidate struct {
		label    string
		severity int
		priority int
	}
	cands := make([]candidate, 0, 4)
	switch t.State {
	case StateDown:
		cands = append(cands, candidate{"DOWN", 3, 3})
	case StateUnknown:
		cands = append(cands, candidate{"UNKNOWN", 1, 3})
	default:
		cands = append(cands, candidate{"UP", 0, 3})
	}
	if t.FreshURL != "" {
		switch t.FreshState {
		case FreshStale:
			cands = append(cands, candidate{"STALE", 3, 2})
		case FreshFresh:
			cands = append(cands, candidate{"UP", 0, 2})
		default:
			cands = append(cands, candidate{"UNKNOWN", 1, 2})
		}
	}
	if IsHTTPS(t.HealthURL) {
		switch t.CertState {
		case CertExpiring:
			cands = append(cands, candidate{"EXPIRING", 2, 1})
		case CertCritical:
			cands = append(cands, candidate{"CRITICAL", 3, 1})
		case CertExpired:
			cands = append(cands, candidate{"EXPIRED", 3, 1})
		case CertOK:
			cands = append(cands, candidate{"UP", 0, 1})
		}
	}
	if t.VersionURL != "" {
		switch t.VersionState {
		case VersionBehind:
			cands = append(cands, candidate{"BEHIND", 2, 0})
		case VersionCurrent:
			cands = append(cands, candidate{"UP", 0, 0})
		}
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if c.severity > best.severity ||
			(c.severity == best.severity && c.priority > best.priority) {
			best = c
		}
	}
	return best.label, best.severity
}
