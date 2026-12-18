package monitor_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
	"github.com/TanSayHuan1999/watchpost/internal/store"
	"github.com/TanSayHuan1999/watchpost/migrations"
)

// TestCheckerAgainstFlappingTarget runs the real checker against a
// real Postgres and a controllable httptest health endpoint, and pins
// the exact event sequence a flap must produce:
//
//	up            -> UNKNOWN->UP
//	down (1st)    -> no event (debounce), still UP
//	down (2nd)    -> UP->DOWN
//	down (3rd)    -> no event
//	up            -> DOWN->UP
//
// Gated on WATCHPOST_TEST_DATABASE_URL; skipped without it.
func TestCheckerAgainstFlappingTarget(t *testing.T) {
	dsn := os.Getenv("WATCHPOST_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WATCHPOST_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, migrations.InitSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, migrations.Stage2SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, migrations.Stage3SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE events, checks, cert_checks, freshness_checks, targets RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}

	var up atomic.Bool
	up.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if up.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	st := &store.PostgresStore{Pool: pool}
	if err := st.SeedTargets(ctx, []monitor.Target{{Name: "flap", HealthURL: ts.URL}}); err != nil {
		t.Fatal(err)
	}
	targets, err := st.ListTargets(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v, err %v", targets, err)
	}
	target := targets[0]
	if target.State != monitor.StateUnknown || target.IntervalSeconds != 60 {
		t.Fatalf("seeded target = %+v, want UNKNOWN/60s", target)
	}

	checker := &monitor.Checker{Store: st}
	check := func() monitor.Result {
		t.Helper()
		res, err := checker.CheckOnce(ctx, target)
		if err != nil {
			t.Fatalf("CheckOnce: %v", err)
		}
		return res
	}
	state := func() monitor.State {
		t.Helper()
		ts, err := st.ListTargets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ts[0].State
	}

	if res := check(); !res.OK || res.StatusCode != 200 {
		t.Fatalf("check 1 = %+v, want ok/200", res)
	}
	if got := state(); got != monitor.StateUp {
		t.Fatalf("after first success state = %s, want UP", got)
	}

	up.Store(false)
	if res := check(); res.OK || res.StatusCode != 500 {
		t.Fatalf("check 2 = %+v, want fail/500", res)
	}
	if got := state(); got != monitor.StateUp {
		t.Fatalf("after one failure state = %s, want UP (debounce)", got)
	}
	check()
	if got := state(); got != monitor.StateDown {
		t.Fatalf("after two failures state = %s, want DOWN", got)
	}
	check() // third failure: no new event

	up.Store(true)
	check()
	if got := state(); got != monitor.StateUp {
		t.Fatalf("after recovery state = %s, want UP", got)
	}

	events, err := st.LatestEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	// LatestEvents is newest-first; reverse to compare chronologically.
	var got [][2]string
	for i := len(events) - 1; i >= 0; i-- {
		got = append(got, [2]string{events[i].FromState, events[i].ToState})
	}
	want := [][2]string{
		{string(monitor.StateUnknown), string(monitor.StateUp)},
		{string(monitor.StateUp), string(monitor.StateDown)},
		{string(monitor.StateDown), string(monitor.StateUp)},
	}
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}

	// Five checks were recorded, and uptime is computable from them:
	// 2 ok of 5 = 40%.
	ts2, err := st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ts2[0].Uptime24hPct == nil || *ts2[0].Uptime24hPct != 40.0 {
		t.Fatalf("uptime24h = %v, want 40", ts2[0].Uptime24hPct)
	}
	if ts2[0].ConsecutiveFailures != 0 {
		t.Fatalf("consecutive failures = %d, want 0 after recovery", ts2[0].ConsecutiveFailures)
	}
}
