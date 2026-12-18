package monitor_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
	"github.com/TanSayHuan1999/watchpost/internal/store"
	"github.com/TanSayHuan1999/watchpost/migrations"
)

// stage2Setup connects to the gated test database, applies both
// migrations and empties every table.
func stage2Setup(t *testing.T) (*pgxpool.Pool, *store.PostgresStore) {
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
	return pool, &store.PostgresStore{Pool: pool}
}

func eventTypes(t *testing.T, pool *pgxpool.Pool, targetID int64, like string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT type FROM events WHERE target_id = $1 AND type LIKE $2 ORDER BY id ASC`, targetID, like)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func selfSignedCert(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestCertChecksAgainstTLSServer runs the real cert fetcher against
// a live TLS server presenting a certificate that expires in 10
// days, and pins the alert semantics: three polls inside the <=14d
// zone produce exactly one cert_expiring event; stepping the
// recorded observations through <=7d and expiry (directly, via the
// store) fires exactly one event per crossing, and a renewal re-arms
// the thresholds silently.
func TestCertChecksAgainstTLSServer(t *testing.T) {
	pool, st := stage2Setup(t)
	ctx := context.Background()

	// +12h buffer so the whole-days computation reads exactly 10
	// even though the fetch happens a moment after generation.
	cert := selfSignedCert(t, time.Now().Add(10*24*time.Hour+12*time.Hour))
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	defer ts.Close()

	if err := st.SeedTargets(ctx, []monitor.Target{{Name: "tlssvc", HealthURL: ts.URL}}); err != nil {
		t.Fatal(err)
	}
	targets, err := st.ListTargets(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v, err %v", targets, err)
	}
	target := targets[0]

	checker := &monitor.Checker{Store: st}
	for i := 0; i < 3; i++ {
		res, err := checker.CheckCertOnce(ctx, target)
		if err != nil {
			t.Fatalf("CheckCertOnce %d: %v", i, err)
		}
		if res.Err != "" {
			t.Fatalf("CheckCertOnce %d: fetch error %q", i, res.Err)
		}
	}

	got, err := st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ct := got[0]
	if ct.CertState != monitor.CertExpiring {
		t.Fatalf("cert state = %q, want EXPIRING", ct.CertState)
	}
	if ct.CertDaysLeft == nil || *ct.CertDaysLeft != 10 {
		t.Fatalf("cert days left = %v, want 10", ct.CertDaysLeft)
	}
	if types := eventTypes(t, pool, target.ID, "cert%"); len(types) != 1 || types[0] != monitor.EventCertExpiring {
		t.Fatalf("cert events after 3 polls = %v, want exactly [cert_expiring]", types)
	}
	var certRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM cert_checks WHERE target_id = $1`, target.ID).Scan(&certRows); err != nil {
		t.Fatal(err)
	}
	if certRows != 3 {
		t.Fatalf("cert_checks rows = %d, want 3 (every observation recorded)", certRows)
	}

	// Walk the zones through the store: <=7d fires cert_expiring a
	// second time, expiry fires cert_expired, neither repeats.
	record := func(notAfter time.Time) *monitor.Event {
		t.Helper()
		ev, err := st.RecordCertResult(ctx, target.ID, monitor.CertResult{At: time.Now(), NotAfter: notAfter})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	if ev := record(time.Now().Add(5 * 24 * time.Hour)); ev == nil || ev.Type != monitor.EventCertExpiring || ev.ToState != string(monitor.CertCritical) {
		t.Fatalf("<=7d crossing event = %+v, want cert_expiring -> CRITICAL", ev)
	}
	if ev := record(time.Now().Add(5 * 24 * time.Hour)); ev != nil {
		t.Fatalf("repeated <=7d observation evented: %+v", ev)
	}
	if ev := record(time.Now().Add(-time.Hour)); ev == nil || ev.Type != monitor.EventCertExpired {
		t.Fatalf("expiry event = %+v, want cert_expired", ev)
	}
	if ev := record(time.Now().Add(-2 * time.Hour)); ev != nil {
		t.Fatalf("repeated expired observation evented: %+v", ev)
	}
	// Renewal: back to OK with no event, thresholds re-armed.
	if ev := record(time.Now().Add(90 * 24 * time.Hour)); ev != nil {
		t.Fatalf("renewal evented: %+v", ev)
	}
	if ev := record(time.Now().Add(10 * 24 * time.Hour)); ev == nil || ev.Type != monitor.EventCertExpiring {
		t.Fatalf("post-renewal <=14d event = %+v, want cert_expiring again", ev)
	}
	wantTypes := []string{monitor.EventCertExpiring, monitor.EventCertExpiring, monitor.EventCertExpired, monitor.EventCertExpiring}
	gotTypes := eventTypes(t, pool, target.ID, "cert%")
	if fmt.Sprint(gotTypes) != fmt.Sprint(wantTypes) {
		t.Fatalf("cert events = %v, want %v", gotTypes, wantTypes)
	}
}

// TestFreshnessChecks drives a controllable freshness endpoint
// through fresh -> stale -> fresh and pins the event sequence:
// backup_fresh once, backup_stale once, backup_fresh once, with
// repeat polls in the same state staying quiet.
func TestFreshnessChecks(t *testing.T) {
	pool, st := stage2Setup(t)
	ctx := context.Background()

	var backupUnix atomic.Int64
	backupUnix.Store(time.Now().Add(-10 * time.Minute).Unix())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fresh" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"last_backup_at": %q}`, time.Unix(backupUnix.Load(), 0).UTC().Format(time.RFC3339))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	seed := monitor.Target{
		Name: "atlas", HealthURL: ts.URL + "/healthz",
		FreshURL: ts.URL + "/fresh", FreshMaxAgeSeconds: 3600,
	}
	if err := st.SeedTargets(ctx, []monitor.Target{seed}); err != nil {
		t.Fatal(err)
	}
	targets, err := st.ListTargets(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v, err %v", targets, err)
	}
	target := targets[0]
	if target.FreshURL != seed.FreshURL || target.FreshMaxAgeSeconds != 3600 {
		t.Fatalf("seeded freshness config = %q/%d, want %q/3600", target.FreshURL, target.FreshMaxAgeSeconds, seed.FreshURL)
	}

	checker := &monitor.Checker{Store: st}
	poll := func() {
		t.Helper()
		res, err := checker.CheckFreshnessOnce(ctx, target)
		if err != nil {
			t.Fatalf("CheckFreshnessOnce: %v", err)
		}
		if res.Err != "" {
			t.Fatalf("CheckFreshnessOnce: fetch error %q", res.Err)
		}
	}
	state := func() monitor.FreshState {
		t.Helper()
		ts2, err := st.ListTargets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ts2[0].FreshState
	}

	poll()
	if got := state(); got != monitor.FreshFresh {
		t.Fatalf("after fresh poll state = %s, want FRESH", got)
	}
	poll() // same verdict: no second event

	backupUnix.Store(time.Now().Add(-2 * time.Hour).Unix()) // ages past the 1h threshold
	poll()
	if got := state(); got != monitor.FreshStale {
		t.Fatalf("after aging past threshold state = %s, want STALE", got)
	}
	poll() // still stale: no second event

	backupUnix.Store(time.Now().Add(-5 * time.Minute).Unix()) // a backup lands
	poll()
	if got := state(); got != monitor.FreshFresh {
		t.Fatalf("after new backup state = %s, want FRESH", got)
	}

	want := []string{monitor.EventBackupFresh, monitor.EventBackupStale, monitor.EventBackupFresh}
	if got := eventTypes(t, pool, target.ID, "backup%"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("backup events = %v, want %v", got, want)
	}
	var freshRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM freshness_checks WHERE target_id = $1`, target.ID).Scan(&freshRows); err != nil {
		t.Fatal(err)
	}
	if freshRows != 5 {
		t.Fatalf("freshness_checks rows = %d, want 5 (every poll recorded)", freshRows)
	}
	got2, err := st.ListTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got2[0].LastBackupAt == nil || time.Since(*got2[0].LastBackupAt) > 10*time.Minute {
		t.Fatalf("last_backup_at = %v, want ~5m ago", got2[0].LastBackupAt)
	}
}
