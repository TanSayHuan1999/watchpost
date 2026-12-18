// Package httpapi is watchpost's HTTP surface: the health endpoint,
// the server-rendered dashboard and the JSON API. The dashboard shows
// only real recorded check data — no sample rows, ever.
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"

	"github.com/TanSayHuan1999/watchpost/internal/monitor"
)

// Reader is the read side of monitor.Store that the HTTP surface needs.
type Reader interface {
	ListTargets(ctx context.Context) ([]monitor.Target, error)
	LatestEvents(ctx context.Context, limit int) ([]monitor.Event, error)
}

// Server serves watchpost's HTTP routes.
type Server struct {
	Store Reader
}

// Routes returns the HTTP handler.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /", s.dashboard)
	mux.HandleFunc("GET /api/targets", s.apiTargets)
	mux.HandleFunc("GET /api/events", s.apiEvents)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) apiTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := s.Store.ListTargets(r.Context())
	if err != nil {
		s.fail(w, "listing targets", err)
		return
	}
	if targets == nil {
		targets = []monitor.Target{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": targets})
}

func (s *Server) apiEvents(w http.ResponseWriter, r *http.Request) {
	events, err := s.Store.LatestEvents(r.Context(), 20)
	if err != nil {
		s.fail(w, "listing events", err)
		return
	}
	if events == nil {
		events = []monitor.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

type dashboardData struct {
	Targets []monitor.Target
	Events  []monitor.Event
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	targets, err := s.Store.ListTargets(r.Context())
	if err != nil {
		s.fail(w, "listing targets", err)
		return
	}
	events, err := s.Store.LatestEvents(r.Context(), 20)
	if err != nil {
		s.fail(w, "listing events", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := dashboardTmpl.Execute(w, dashboardData{Targets: targets, Events: events}); err != nil {
		log.Printf("rendering dashboard: %v", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	log.Printf("%s: %v", what, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": what})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// --- template helpers -------------------------------------------------

func badgeClass(s monitor.State) string {
	switch s {
	case monitor.StateUp:
		return "up"
	case monitor.StateDown:
		return "down"
	default:
		return "unknown"
	}
}

func fmtTime(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return t.UTC().Format("Jan 2, 15:04:05 UTC")
}

func fmtEventTime(t time.Time) string {
	return t.UTC().Format("Jan 2, 15:04:05 UTC")
}

func fmtUptime(p *float64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", *p)
}

func fmtLatency(t monitor.Target) string {
	if t.LastCheckAt == nil {
		return "—"
	}
	return fmt.Sprintf("%d ms", t.LastLatencyMs)
}

var dashboardTmpl = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"badge":   badgeClass,
	"ftime":   fmtTime,
	"etime":   fmtEventTime,
	"uptime":  fmtUptime,
	"latency": fmtLatency,
	"arrow":   func(e monitor.Event) string { return fmt.Sprintf("%s → %s", e.FromState, e.ToState) },
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>watchpost — service watchdog</title>
<style>
  body { background: #0b1220; color: #e2e8f0; font-family: ui-sans-serif, system-ui, sans-serif;
         margin: 0; padding: 24px 16px 48px; }
  main { max-width: 960px; margin: 0 auto; }
  h1 { font-size: 22px; margin: 0 0 4px; }
  h1 .accent { color: #2dd4bf; }
  p.sub { color: #94a3b8; margin: 0 0 20px; font-size: 14px; }
  h2 { font-size: 15px; color: #94a3b8; text-transform: uppercase; letter-spacing: .06em;
       margin: 28px 0 10px; }
  section { background: #111c30; border: 1px solid #1e293b; border-radius: 12px;
            padding: 8px 16px; }
  table { width: 100%; border-collapse: collapse; font-size: 14px; }
  th, td { text-align: left; padding: 8px; border-bottom: 1px solid #1e293b; }
  tr:last-child td { border-bottom: 0; }
  th { color: #94a3b8; font-weight: 600; }
  .badge { display: inline-block; padding: 2px 10px; border-radius: 999px;
           font-size: 12px; font-weight: 700; }
  .badge.up { background: #052e16; color: #4ade80; border: 1px solid #166534; }
  .badge.down { background: #2e0505; color: #f87171; border: 1px solid #991b1b; }
  .badge.unknown { background: #1e293b; color: #94a3b8; border: 1px solid #334155; }
  .empty { color: #64748b; padding: 12px 8px; font-size: 14px; }
  .detail { color: #94a3b8; }
</style>
</head>
<body>
<main>
  <h1><span class="accent">watchpost</span> — service watchdog</h1>
  <p class="sub">Health checks every minute. Two failures in a row means DOWN; the first success means UP again. Only real recorded checks are shown.</p>

  <h2>Targets</h2>
  <section>
  {{if .Targets}}
    <table>
      <tr><th>Target</th><th>State</th><th>Last check</th><th>Latency</th><th>Failures</th><th>Uptime 24h</th></tr>
      {{range .Targets}}
      <tr>
        <td>{{.Name}}</td>
        <td><span class="badge {{badge .State}}">{{.State}}</span></td>
        <td>{{ftime .LastCheckAt}}</td>
        <td>{{latency .}}</td>
        <td>{{.ConsecutiveFailures}}</td>
        <td>{{uptime .Uptime24hPct}}</td>
      </tr>
      {{end}}
    </table>
  {{else}}
    <p class="empty">No targets registered yet.</p>
  {{end}}
  </section>

  <h2>Latest events</h2>
  <section>
  {{if .Events}}
    <table>
      <tr><th>When</th><th>Target</th><th>Transition</th><th>Detail</th></tr>
      {{range .Events}}
      <tr>
        <td>{{etime .At}}</td>
        <td>{{.Target}}</td>
        <td><span class="badge {{badge .ToState}}">{{arrow .}}</span></td>
        <td class="detail">{{.Detail}}</td>
      </tr>
      {{end}}
    </table>
  {{else}}
    <p class="empty">No state transitions yet — quiet is good.</p>
  {{end}}
  </section>
</main>
</body>
</html>`))
