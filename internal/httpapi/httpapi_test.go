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
			ID: 1, TargetID: 1, Target: "settle", FromState: monitor.StateUnknown,
			ToState: monitor.StateUp, At: now, Detail: "health check ok (HTTP 200, 42 ms)",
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
		evBody.Events[0].ToState != monitor.StateUp {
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
