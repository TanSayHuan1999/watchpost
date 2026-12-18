package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
)

type fakeReader struct {
	targets []monitor.Target
	events  []monitor.Event
}

func (f *fakeReader) ListTargets(context.Context) ([]monitor.Target, error) {
	return f.targets, nil
}

func (f *fakeReader) LatestEvents(context.Context, int) ([]monitor.Event, error) {
	return f.events, nil
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	rec := get(t, (&Server{Store: &fakeReader{}}).Routes(), "/healthz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}

func TestAPITargetsAndEvents(t *testing.T) {
	up := true
	now := time.Now().UTC()
	uptime := 99.5
	srv := (&Server{Store: &fakeReader{
		targets: []monitor.Target{{
			ID: 1, Name: "settle", HealthURL: "https://settle.eveningstack.com/healthz",
			IntervalSeconds: 60, State: monitor.StateUp, LastCheckAt: &now,
			LastOK: &up, LastStatusCode: 200, LastLatencyMs: 42, Uptime24hPct: &uptime,
		}},
		events: []monitor.Event{{
			ID: 1, TargetID: 1, Target: "settle", Type: monitor.EventHealth,
			FromState: string(monitor.StateUnknown), ToState: string(monitor.StateUp),
			At: now, Detail: "health check ok (HTTP 200, 42 ms)",
		}},
	}}).Routes()

	rec := get(t, srv, "/api/targets")
	var body struct {
		Targets []monitor.Target `json:"targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Targets) != 1 ||
		body.Targets[0].State != monitor.StateUp {
		t.Fatalf("api/targets = %s (err %v)", rec.Body.String(), err)
	}

	rec = get(t, srv, "/api/events")
	var evBody struct {
		Events []monitor.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &evBody); err != nil || len(evBody.Events) != 1 ||
		evBody.Events[0].ToState != string(monitor.StateUp) {
		t.Fatalf("api/events = %s (err %v)", rec.Body.String(), err)
	}
}

func TestDashboardRenders(t *testing.T) {
	srv := (&Server{Store: &fakeReader{}}).Routes()
	rec := get(t, srv, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "watchpost") {
		t.Fatalf("dashboard = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "No targets registered yet.") {
		t.Fatalf("dashboard missing empty state: %s", rec.Body.String())
	}
}

// TestDashboardStage3Cells pins the version cell and the alert
// note: a BEHIND target shows "BEHIND" with its short deployed sha,
// a CURRENT one shows "current", an unconfigured one the grey dash;
// events carry their alert outcome as a note.
func TestDashboardStage3Cells(t *testing.T) {
	now := time.Now().UTC()
	srv := (&Server{Store: &fakeReader{
		targets: []monitor.Target{
			{
				ID: 1, Name: "behindsvc", HealthURL: "https://b.example/healthz",
				IntervalSeconds: 60, State: monitor.StateUp,
				VersionURL: "https://b.example/version", VersionRepo: "o/behindsvc",
				VersionState: monitor.VersionBehind, DeployedSHA: "aaaa1111bbbb",
			},
			{
				ID: 2, Name: "currentsvc", HealthURL: "https://c.example/healthz",
				IntervalSeconds: 60, State: monitor.StateUp,
				VersionURL: "https://c.example/version", VersionRepo: "o/currentsvc",
				VersionState: monitor.VersionCurrent, DeployedSHA: "bbbb2222cccc",
			},
			{
				ID: 3, Name: "plain", HealthURL: "http://plain.example/healthz",
				IntervalSeconds: 60, State: monitor.StateUp,
			},
		},
		events: []monitor.Event{
			{ID: 1, TargetID: 1, Target: "behindsvc", Type: monitor.EventVersionDrift,
				FromState: "CURRENT", ToState: "BEHIND", At: now,
				Detail: "deployed aaaa111 is behind main cccc333 (o/behindsvc)", AlertStatus: monitor.AlertSent},
			{ID: 2, TargetID: 3, Target: "plain", Type: monitor.EventHealth,
				FromState: "UP", ToState: "DOWN", At: now,
				Detail: "health check failed", AlertStatus: monitor.AlertNotConfigured},
			{ID: 3, TargetID: 3, Target: "plain", Type: monitor.EventHealth,
				FromState: "UNKNOWN", ToState: "UP", At: now, Detail: "health check ok"},
		},
	}}).Routes()
	rec := get(t, srv, "/")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard = %d", rec.Code)
	}
	for _, want := range []string{"BEHIND", "aaaa111", "current", "bbbb222", "alert: sent", "alert: not configured"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard missing %q:\n%s", want, body)
		}
	}
}

// TestAPIEventsAlertStatus pins alert_status in the events API: the
// store-computed outcome rides along on the event JSON.
func TestAPIEventsAlertStatus(t *testing.T) {
	now := time.Now().UTC()
	srv := (&Server{Store: &fakeReader{
		events: []monitor.Event{{
			ID: 1, TargetID: 1, Target: "settle", Type: monitor.EventVersionDrift,
			FromState: "CURRENT", ToState: "BEHIND", At: now,
			Detail: "deployed aaaa111 is behind main", AlertStatus: monitor.AlertFailed,
		}},
	}}).Routes()
	rec := get(t, srv, "/api/events")
	var body struct {
		Events []monitor.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Events) != 1 {
		t.Fatalf("api/events = %s (err %v)", rec.Body.String(), err)
	}
	if body.Events[0].AlertStatus != monitor.AlertFailed {
		t.Fatalf("alert_status = %q, want %q", body.Events[0].AlertStatus, monitor.AlertFailed)
	}
}

// TestAPITargetsOverallStatus pins the computed overall_status: the
// worst component wins, so a healthy service with a stale backup
// reports STALE, not UP.
func TestAPITargetsOverallStatus(t *testing.T) {
	srv := (&Server{Store: &fakeReader{
		targets: []monitor.Target{{
			ID: 1, Name: "atlas", HealthURL: "https://atlas.example/healthz",
			IntervalSeconds: 60, State: monitor.StateUp,
			FreshURL: "https://atlas.example/fresh", FreshMaxAgeSeconds: 93600,
			FreshState: monitor.FreshStale,
		}},
	}}).Routes()
	rec := get(t, srv, "/api/targets")
	var body struct {
		Targets []struct {
			Name          string `json:"name"`
			OverallStatus string `json:"overall_status"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Targets) != 1 {
		t.Fatalf("api/targets = %s (err %v)", rec.Body.String(), err)
	}
	if body.Targets[0].OverallStatus != "STALE" {
		t.Fatalf("overall_status = %q, want STALE", body.Targets[0].OverallStatus)
	}
}

// TestDashboardStage2Cells pins the cert and backup cells: an
// expiring cert shows its days left, a stale backup shows its age
// and the STALE marker, and an HTTP-only target shows the grey dash.
func TestDashboardStage2Cells(t *testing.T) {
	now := time.Now().UTC()
	days := 10
	backup := now.Add(-30 * time.Hour)
	srv := (&Server{Store: &fakeReader{
		targets: []monitor.Target{
			{
				ID: 1, Name: "atlas", HealthURL: "https://atlas.example/healthz",
				IntervalSeconds: 60, State: monitor.StateUp,
				CertState: monitor.CertExpiring, CertDaysLeft: &days,
				FreshURL: "https://atlas.example/fresh", FreshMaxAgeSeconds: 93600,
				FreshState: monitor.FreshStale, LastBackupAt: &backup,
			},
			{
				ID: 2, Name: "plain", HealthURL: "http://plain.example/healthz",
				IntervalSeconds: 60, State: monitor.StateUp,
			},
		},
	}}).Routes()
	rec := get(t, srv, "/")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard = %d", rec.Code)
	}
	for _, want := range []string{"10d", "STALE", "1d6h ago"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard missing %q:\n%s", want, body)
		}
	}
}
