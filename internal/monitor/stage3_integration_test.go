package monitor_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
	"github.com/TanSayHuan1999/watchpost/internal/store"
	"github.com/TanSayHuan1999/watchpost/migrations"
)

// stage3Setup connects to the gated test database, applies all
// three migrations and empties every table (alerts and
// version_checks included).
func stage3Setup(t *testing.T) (*pgxpool.Pool, *store.PostgresStore) {
	t.Helper()
	dsn := os.Getenv("WATCHPOST_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WATCHPOST_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, sql := range []string{migrations.InitSQL, migrations.Stage2SQL, migrations.Stage3SQL} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `TRUNCATE alerts, version_checks, events, checks, cert_checks, freshness_checks, targets RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	return pool, &store.PostgresStore{Pool: pool}
}

// ntfyStub is a capturing ntfy server for integration tests.
type ntfyStub struct {
	mu     sync.Mutex
	titles []string
	bodies []string
}

func (n *ntfyStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n.mu.Lock()
		n.titles = append(n.titles, r.Header.Get("Title"))
		n.bodies = append(n.bodies, string(b))
		n.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
}

func (n *ntfyStub) posts() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.titles)
}

func (n *ntfyStub) title(i int) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.titles[i]
}

const (
	headSHA     = "aaaa1111bbbb2222cccc3333dddd4444eeee5555"
	oldSHA      = "ffff0000ffff0000ffff0000ffff0000ffff0000"
	testVersion = "testowner/testrepo"
)

// versionRig wires a controllable app (health + version endpoints),
// a stub GitHub API and a capturing ntfy server to a checker whose
// dispatcher records into the real store.
type versionRig struct {
	pool     *pgxpool.Pool
	st       *store.PostgresStore
	checker  *monitor.Checker
	target   monitor.Target
	ntfy     *ntfyStub
	up       atomic.Bool
	deployed atomic.Value // string
	verOK    atomic.Bool
}

func newVersionRig(t *testing.T, ntfyTopic string) *versionRig {
	t.Helper()
	pool, st := stage3Setup(t)
	ctx := context.Background()
	rig := &versionRig{pool: pool, st: st, ntfy: &ntfyStub{}}
	rig.up.Store(true)
	rig.verOK.Store(true)
	rig.deployed.Store(headSHA)

	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if rig.up.Load() {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		case "/version":
			if !rig.verOK.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"commit": %q}`, rig.deployed.Load())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(app.Close)

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+testVersion+"/commits/main" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"sha": %q}`, headSHA)
	}))
	t.Cleanup(gh.Close)

	ntfySrv := httptest.NewServer(rig.ntfy.handler())
	t.Cleanup(ntfySrv.Close)

	seed := monitor.Target{
		Name: "appsvc", HealthURL: app.URL + "/healthz",
		VersionURL: app.URL + "/version", VersionRepo: testVersion,
	}
	if err := st.SeedTargets(ctx, []monitor.Target{seed}); err != nil {
		t.Fatal(err)
	}
	targets, err := st.ListTargets(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v, err %v", targets, err)
	}
	rig.target = targets[0]
	if rig.target.VersionURL != seed.VersionURL || rig.target.VersionRepo != testVersion {
		t.Fatalf("seeded version config = %q/%q", rig.target.VersionURL, rig.target.VersionRepo)
	}

	rig.checker = &monitor.Checker{
		Store:         st,
		GitHubAPIBase: gh.URL,
		Alerter: &monitor.Dispatcher{
			Sender:   &monitor.NtfySender{Server: ntfySrv.URL, Topic: ntfyTopic},
			Recorder: st,
		},
	}
	return rig
}

func (r *versionRig) pollVersion(t *testing.T) {
	t.Helper()
	res, err := r.checker.CheckVersionOnce(context.Background(), r.target)
	if err != nil {
		t.Fatalf("CheckVersionOnce: %v", err)
	}
	if res.Err != "" {
		t.Fatalf("CheckVersionOnce: fetch error %q", res.Err)
	}
}

func (r *versionRig) targetNow(t *testing.T) monitor.Target {
	t.Helper()
	ts, err := r.st.ListTargets(context.Background())
	if err != nil || len(ts) != 1 {
		t.Fatalf("targets = %v, err %v", ts, err)
	}
	return ts[0]
}

func (r *versionRig) alertRows(t *testing.T) (count int, lastOK bool, lastErr string) {
	t.Helper()
	ctx := context.Background()
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM alerts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 0 {
		if err := r.pool.QueryRow(ctx, `SELECT ok, error FROM alerts ORDER BY id DESC LIMIT 1`).Scan(&lastOK, &lastErr); err != nil {
			t.Fatal(err)
		}
	}
	return count, lastOK, lastErr
}

// TestVersionDriftAndAlerts is the stage-3 end-to-end: version
// polls against a stub app and a stub GitHub API, with a capturing
// ntfy server. It pins: CURRENT on match and on short-sha prefix;
// exactly one version_drift event + one captured alert on entering
// BEHIND; silence while BEHIND persists; health DOWN and recovery
// alerts through the same dispatcher; exactly one version_current
// event + alert on recovery; every poll in version_checks; the
// alert outcome riding on the event.
func TestVersionDriftAndAlerts(t *testing.T) {
	rig := newVersionRig(t, "wp-test-topic")
	ctx := context.Background()

	// Match: CURRENT, no event, no alert.
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionCurrent ||
		got.DeployedSHA != headSHA || got.HeadSHA != headSHA {
		t.Fatalf("after match: state=%s deployed=%q head=%q", got.VersionState, got.DeployedSHA, got.HeadSHA)
	}
	// Short deployed sha (a prefix of head): still CURRENT, silent.
	rig.deployed.Store("aaaa111")
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionCurrent {
		t.Fatalf("after short-sha match: state=%s, want CURRENT", got.VersionState)
	}
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); len(types) != 0 {
		t.Fatalf("version events while current = %v, want none", types)
	}
	if rig.ntfy.posts() != 0 {
		t.Fatalf("ntfy posts while current = %d, want 0", rig.ntfy.posts())
	}

	// Drift: BEHIND, exactly one event and one alert.
	rig.deployed.Store(oldSHA)
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionBehind ||
		got.DeployedSHA != oldSHA || got.HeadSHA != headSHA {
		t.Fatalf("after drift: state=%s deployed=%q head=%q", got.VersionState, got.DeployedSHA, got.HeadSHA)
	}
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); fmt.Sprint(types) != fmt.Sprint([]string{monitor.EventVersionDrift}) {
		t.Fatalf("version events = %v, want [version_drift]", types)
	}
	if rig.ntfy.posts() != 1 || rig.ntfy.title(0) != "watchpost: appsvc is BEHIND main" {
		t.Fatalf("ntfy posts = %d, first title = %q", rig.ntfy.posts(), rig.ntfy.title(0))
	}
	if n, ok, _ := rig.alertRows(t); n != 1 || !ok {
		t.Fatalf("alerts = %d ok=%v, want 1 ok row", n, ok)
	}

	// Still BEHIND: the poll records, but no second event or alert.
	rig.pollVersion(t)
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); len(types) != 1 {
		t.Fatalf("version events after repeat poll = %v, want still 1", types)
	}
	if rig.ntfy.posts() != 1 {
		t.Fatalf("ntfy posts after repeat poll = %d, want 1", rig.ntfy.posts())
	}

	// Health DOWN and recovery alert through the same dispatcher.
	rig.up.Store(false)
	for i := 0; i < 2; i++ {
		if _, err := rig.checker.CheckOnce(ctx, rig.target); err != nil {
			t.Fatal(err)
		}
	}
	if rig.ntfy.posts() != 2 || rig.ntfy.title(1) != "watchpost: appsvc is DOWN" {
		t.Fatalf("after DOWN: posts=%d title=%q", rig.ntfy.posts(), rig.ntfy.title(1))
	}
	rig.up.Store(true)
	if _, err := rig.checker.CheckOnce(ctx, rig.target); err != nil {
		t.Fatal(err)
	}
	if rig.ntfy.posts() != 3 || rig.ntfy.title(2) != "watchpost: appsvc is back UP" {
		t.Fatalf("after recovery: posts=%d title=%q", rig.ntfy.posts(), rig.ntfy.title(2))
	}

	// Deploy catches up: CURRENT, version_current event + alert.
	rig.deployed.Store(headSHA)
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionCurrent {
		t.Fatalf("after catch-up: state=%s, want CURRENT", got.VersionState)
	}
	wantTypes := []string{monitor.EventVersionDrift, monitor.EventVersionCurrent}
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); fmt.Sprint(types) != fmt.Sprint(wantTypes) {
		t.Fatalf("version events = %v, want %v", types, wantTypes)
	}
	if rig.ntfy.posts() != 4 || rig.ntfy.title(3) != "watchpost: appsvc is current again" {
		t.Fatalf("after catch-up: posts=%d title=%q", rig.ntfy.posts(), rig.ntfy.title(3))
	}
	if n, ok, _ := rig.alertRows(t); n != 4 || !ok {
		t.Fatalf("alerts = %d ok=%v, want 4 ok rows", n, ok)
	}

	// Every version poll was recorded: match, short match, drift,
	// repeat, catch-up = 5.
	var vrows int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM version_checks WHERE target_id = $1`, rig.target.ID).Scan(&vrows); err != nil {
		t.Fatal(err)
	}
	if vrows != 5 {
		t.Fatalf("version_checks rows = %d, want 5", vrows)
	}

	// The drift event carries its alert outcome.
	events, err := rig.st.LatestEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == monitor.EventVersionDrift && e.AlertStatus != monitor.AlertSent {
			t.Fatalf("drift event alert_status = %q, want %q", e.AlertStatus, monitor.AlertSent)
		}
	}
}

// TestVersionAlertNotConfigured pins the honesty rule: with no
// NTFY_TOPIC, the drift event still fires, nothing is posted, and
// the alerts table records the attempt as 'ntfy not configured' —
// visible on the event itself.
func TestVersionAlertNotConfigured(t *testing.T) {
	rig := newVersionRig(t, "")
	ctx := context.Background()

	rig.deployed.Store(oldSHA)
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionBehind {
		t.Fatalf("state = %s, want BEHIND", got.VersionState)
	}
	if rig.ntfy.posts() != 0 {
		t.Fatalf("ntfy posts = %d, want 0 (no topic configured)", rig.ntfy.posts())
	}
	n, ok, errText := rig.alertRows(t)
	if n != 1 || ok || errText != monitor.ErrNtfyNotConfigured {
		t.Fatalf("alerts = %d ok=%v err=%q, want 1 row, ok=false, %q", n, ok, errText, monitor.ErrNtfyNotConfigured)
	}
	events, err := rig.st.LatestEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].AlertStatus != monitor.AlertNotConfigured {
		t.Fatalf("events = %+v, want the drift event marked not_configured", events)
	}
}

// TestVersionFetchFailureIsUnknown pins the failed-poll semantics:
// a version endpoint that errors flips the verdict to UNKNOWN (no
// event, no alert), keeps the last known shas, and the next good
// poll recovers to CURRENT without a version_current event (that
// event is only for returning from BEHIND).
func TestVersionFetchFailureIsUnknown(t *testing.T) {
	rig := newVersionRig(t, "wp-test-topic")
	ctx := context.Background()

	rig.pollVersion(t) // CURRENT first
	rig.verOK.Store(false)
	res, err := rig.checker.CheckVersionOnce(ctx, rig.target)
	if err != nil {
		t.Fatalf("CheckVersionOnce: %v", err)
	}
	if res.Err == "" {
		t.Fatal("failed fetch: VersionResult.Err is empty")
	}
	got := rig.targetNow(t)
	if got.VersionState != monitor.VersionUnknown {
		t.Fatalf("state = %s, want UNKNOWN", got.VersionState)
	}
	if got.DeployedSHA != headSHA || got.HeadSHA != headSHA {
		t.Fatalf("shas after failed poll = %q/%q, want the last known pair kept", got.DeployedSHA, got.HeadSHA)
	}
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); len(types) != 0 {
		t.Fatalf("version events = %v, want none", types)
	}
	if rig.ntfy.posts() != 0 {
		t.Fatalf("ntfy posts = %d, want 0", rig.ntfy.posts())
	}
	var errRows int
	if err := rig.pool.QueryRow(ctx,
		`SELECT count(*) FROM version_checks WHERE target_id = $1 AND error <> ''`, rig.target.ID).Scan(&errRows); err != nil {
		t.Fatal(err)
	}
	if errRows != 1 {
		t.Fatalf("version_checks rows with error = %d, want 1", errRows)
	}

	rig.verOK.Store(true)
	rig.pollVersion(t)
	if got := rig.targetNow(t); got.VersionState != monitor.VersionCurrent {
		t.Fatalf("after recovery: state = %s, want CURRENT", got.VersionState)
	}
	if types := eventTypes(t, rig.pool, rig.target.ID, "version%"); len(types) != 0 {
		t.Fatalf("version events after UNKNOWN->CURRENT = %v, want none", types)
	}
}
