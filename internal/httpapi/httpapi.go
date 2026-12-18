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

// targetJSON is a target as the API serves it: the stored fields
// plus the computed overall status (worst of health, cert and
// freshness), which is derived, never stored.
type targetJSON struct {
	monitor.Target
	OverallStatus string `json:"overall_status"`
}

func (s *Server) apiTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := s.Store.ListTargets(r.Context())
	if err != nil {
		s.fail(w, "listing targets", err)
		return
	}
	out := make([]targetJSON, 0, len(targets))
	for _, t := range targets {
		label, _ := t.OverallStatus()
		out = append(out, targetJSON{Target: t, OverallStatus: label})
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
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

// targetRow is one dashboard row: the target plus everything the
// template renders precomputed — the overall badge, and the cert,
// backup and version cells with their severity classes — so the
// template itself stays free of logic.
type targetRow struct {
	monitor.Target
	OverallLabel string
	OverallClass string
	HealthClass  string
	CertText     string
	CertClass    string
	BackupText   string
	BackupClass  string
	VersionText  string
	VersionClass string
}

type dashboardData struct {
	Targets []targetRow
	Events  []monitor.Event
}

func makeRow(t monitor.Target, now time.Time) targetRow {
	label, severity := t.OverallStatus()
	row := targetRow{
		Target:       t,
		OverallLabel: label,
		OverallClass: severityClass(severity),
		HealthClass:  badgeClass(t.State),
		CertText:     "—",
		BackupText:   "—",
		VersionText:  "—",
	}
	if monitor.IsHTTPS(t.HealthURL) && t.CertDaysLeft != nil {
		switch t.CertState {
		case monitor.CertExpired:
			row.CertText, row.CertClass = "expired", "bad"
		case monitor.CertCritical:
			row.CertText, row.CertClass = fmt.Sprintf("%dd", *t.CertDaysLeft), "bad"
		case monitor.CertExpiring:
			row.CertText, row.CertClass = fmt.Sprintf("%dd", *t.CertDaysLeft), "warn"
		default:
			row.CertText = fmt.Sprintf("%dd", *t.CertDaysLeft)
		}
	}
	if t.FreshURL != "" && t.FreshState != "" {
		switch {
		case t.LastBackupAt == nil:
			row.BackupText, row.BackupClass = "never", "bad"
		default:
			age := now.Sub(*t.LastBackupAt)
			row.BackupText = monitor.FormatAge(age) + " ago"
			if t.FreshState == monitor.FreshStale {
				row.BackupText += " · STALE"
				row.BackupClass = "bad"
			}
		}
	}
	if t.VersionURL != "" {
		switch t.VersionState {
		case monitor.VersionCurrent:
			row.VersionText = "current"
		case monitor.VersionBehind:
			row.VersionText, row.VersionClass = "BEHIND", "warn"
		case monitor.VersionUnknown:
			row.VersionText = "unknown"
		default:
			row.VersionText = "not checked yet"
		}
		if t.DeployedSHA != "" {
			row.VersionText += " (" + monitor.ShortSHA(t.DeployedSHA) + ")"
		}
	}
	return row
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
	now := time.Now()
	rows := make([]targetRow, 0, len(targets))
	for _, t := range targets {
		rows = append(rows, makeRow(t, now))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := dashboardTmpl.Execute(w, dashboardData{Targets: rows, Events: events}); err != nil {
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

// severityClass maps OverallStatus severities to badge classes:
// 0 fine, 1 unknown, 2 warning, 3 bad.
func severityClass(severity int) string {
	switch severity {
	case 0:
		return "up"
	case 2:
		return "warn"
	case 3:
		return "down"
	default:
		return "unknown"
	}
}

// eventBadgeClass colours an event by its destination state, across
// all four vocabularies (health, cert, freshness, version).
func eventBadgeClass(e monitor.Event) string {
	switch e.ToState {
	case "UP", "FRESH", "OK", "CURRENT":
		return "up"
	case "EXPIRING", "BEHIND":
		return "warn"
	case "DOWN", "STALE", "CRITICAL", "EXPIRED":
		return "down"
	default:
		return "unknown"
	}
}

// alertNote renders an event's alert outcome for the events list:
// "alert: sent", "alert: failed" or "alert: not configured" — and
// "" for events no alert was recorded for.
func alertNote(e monitor.Event) string {
	switch e.AlertStatus {
	case monitor.AlertSent:
		return "alert: sent"
	case monitor.AlertFailed:
		return "alert: failed"
	case monitor.AlertNotConfigured:
		return "alert: not configured"
	default:
		return ""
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
	"ftime":   fmtTime,
	"etime":   fmtEventTime,
	"uptime":  fmtUptime,
	"latency": fmtLatency,
	"evbadge": eventBadgeClass,
	"alert":   alertNote,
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
  .badge.warn { background: #2e2005; color: #fbbf24; border: 1px solid #92400e; }
  .badge.unknown { background: #1e293b; color: #94a3b8; border: 1px solid #334155; }
  .warn { color: #fbbf24; }
  .bad { color: #f87171; }
  .empty { color: #64748b; padding: 12px 8px; font-size: 14px; }
  .detail { color: #94a3b8; }
</style>
</head>
<body>
<main>
  <h1><span class="accent">watchpost</span> — service watchdog</h1>
  <p class="sub">Health checks every minute (two failures in a row means DOWN), certificate expiry hourly, backup freshness every 10 minutes, deployed version vs GitHub main every 30 minutes. The status badge is the worst of the four. Alert-worthy changes are pushed via ntfy and every attempt is recorded on its event. Only real recorded checks are shown.</p>

  <h2>Targets</h2>
  <section>
  {{if .Targets}}
    <table>
      <tr><th>Target</th><th>Status</th><th>Health</th><th>Cert</th><th>Backup</th><th>Version</th><th>Last check</th><th>Latency</th><th>Uptime 24h</th></tr>
      {{range .Targets}}
      <tr>
        <td>{{.Name}}</td>
        <td><span class="badge {{.OverallClass}}">{{.OverallLabel}}</span></td>
        <td><span class="badge {{.HealthClass}}">{{.State}}</span>{{if .ConsecutiveFailures}} <span class="detail">×{{.ConsecutiveFailures}}</span>{{end}}</td>
        <td><span class="{{.CertClass}}">{{.CertText}}</span></td>
        <td><span class="{{.BackupClass}}">{{.BackupText}}</span></td>
        <td><span class="{{.VersionClass}}">{{.VersionText}}</span></td>
        <td>{{ftime .LastCheckAt}}</td>
        <td>{{latency .Target}}</td>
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
        <td><span class="badge {{evbadge .}}">{{arrow .}}</span></td>
        <td class="detail">{{.Detail}}{{if alert .}} · {{alert .}}{{end}}</td>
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
