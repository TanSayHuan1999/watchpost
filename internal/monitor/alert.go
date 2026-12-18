package monitor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Stage 3 turns events into phone alerts. The channel is ntfy: a
// plain HTTP POST to {server}/{topic}, no account, no key — Say
// Huan subscribes to a long random topic name in the ntfy app, and
// the topic name itself is the only secret.
//
// Two honesty rules shape this file:
//   - Every alert-worthy event produces exactly one alerts row,
//     even when ntfy is not configured (ok=false, error
//     'ntfy not configured'). An alert that silently never left the
//     building is the failure this whole project exists to catch;
//     watchpost does not commit it itself.
//   - Alerting never blocks or crashes checking: sends happen after
//     the event is recorded, failures are retried once, recorded,
//     and swallowed.

// Alert channel names recorded in the alerts table.
const (
	AlertChannelNtfy = "ntfy"
	// ErrNtfyNotConfigured is the alerts.error text recorded when an
	// alert-worthy event fires with no NTFY_TOPIC set.
	ErrNtfyNotConfigured = "ntfy not configured"
)

// Alert statuses surfaced on events (API + dashboard): the latest
// alert attempt's outcome for that event.
const (
	AlertSent          = "sent"
	AlertFailed        = "failed"
	AlertNotConfigured = "not_configured"
)

// AlertWorthy reports whether an event should produce a phone
// alert. The list is the stage-3 scope: health going DOWN and
// recovering, cert thresholds, backup going stale and recovering,
// version drift and recovery. A health event is a recovery only
// when it leaves DOWN — the first-ever UNKNOWN→UP sighting is not
// news, it is the starting state.
func AlertWorthy(ev *Event) bool {
	switch ev.Type {
	case EventHealth:
		return ev.ToState == string(StateDown) ||
			(ev.FromState == string(StateDown) && ev.ToState == string(StateUp))
	case EventCertExpiring, EventCertExpired,
		EventBackupStale, EventBackupFresh,
		EventVersionDrift, EventVersionCurrent:
		return true
	}
	return false
}

// AlertMessage builds the plain-language ntfy title and body for an
// event: the title names the target and what changed, the body is
// the event's own recorded detail plus when it happened.
func AlertMessage(ev *Event) (title, body string) {
	switch {
	case ev.Type == EventHealth && ev.ToState == string(StateDown):
		title = fmt.Sprintf("watchpost: %s is DOWN", ev.Target)
	case ev.Type == EventHealth:
		title = fmt.Sprintf("watchpost: %s is back UP", ev.Target)
	case ev.Type == EventCertExpiring:
		title = fmt.Sprintf("watchpost: %s certificate expiring", ev.Target)
	case ev.Type == EventCertExpired:
		title = fmt.Sprintf("watchpost: %s certificate EXPIRED", ev.Target)
	case ev.Type == EventBackupStale:
		title = fmt.Sprintf("watchpost: %s backup is STALE", ev.Target)
	case ev.Type == EventBackupFresh:
		title = fmt.Sprintf("watchpost: %s backup is fresh again", ev.Target)
	case ev.Type == EventVersionDrift:
		title = fmt.Sprintf("watchpost: %s is BEHIND main", ev.Target)
	case ev.Type == EventVersionCurrent:
		title = fmt.Sprintf("watchpost: %s is current again", ev.Target)
	default:
		title = fmt.Sprintf("watchpost: %s %s", ev.Target, ev.Type)
	}
	body = fmt.Sprintf("%s (%s)", ev.Detail, ev.At.UTC().Format("2006-01-02 15:04 UTC"))
	return title, body
}

// errNotConfigured is returned by NtfySender.Send when no topic is
// configured; its text is what lands in the alerts table.
var errNotConfigured = errors.New(ErrNtfyNotConfigured)

// NtfySender publishes one message per call to an ntfy topic.
type NtfySender struct {
	Server string // base URL, e.g. https://ntfy.sh
	Topic  string // empty means unconfigured
	Client *http.Client
}

func (s *NtfySender) httpClient() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// Send posts one message, retrying once on failure. With no topic
// configured it sends nothing and returns errNotConfigured, so the
// caller can record the attempt honestly.
func (s *NtfySender) Send(ctx context.Context, title, body string) error {
	if s.Topic == "" {
		return errNotConfigured
	}
	err := s.post(ctx, title, body)
	if err != nil {
		err = s.post(ctx, title, body) // one retry, then give up
	}
	return err
}

func (s *NtfySender) post(ctx context.Context, title, body string) error {
	url := strings.TrimSuffix(s.Server, "/") + "/" + s.Topic
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Title", title)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// AlertRecorder persists one alert attempt per call. The store
// implements it against the alerts table.
type AlertRecorder interface {
	RecordAlert(ctx context.Context, eventID int64, channel string, ok bool, errText string) error
}

// Dispatcher turns alert-worthy events into ntfy messages and
// records every attempt. It is safe to leave a Checker's
// Alerter nil (no dispatch at all); main always wires one, so an
// unconfigured topic still produces its 'ntfy not configured' rows.
type Dispatcher struct {
	Sender   *NtfySender
	Recorder AlertRecorder
	Logf     func(format string, args ...any)
}

// Dispatch sends the alert for ev (when it is alert-worthy) and
// records the attempt. It never returns an error: a failed send is
// recorded on the alerts row and logged, and checking carries on.
func (d *Dispatcher) Dispatch(ctx context.Context, ev *Event) {
	if ev == nil || !AlertWorthy(ev) {
		return
	}
	title, body := AlertMessage(ev)
	sendErr := d.Sender.Send(ctx, title, body)
	ok := sendErr == nil
	errText := ""
	if sendErr != nil {
		errText = sendErr.Error()
	}
	if d.Recorder != nil {
		if err := d.Recorder.RecordAlert(ctx, ev.ID, AlertChannelNtfy, ok, errText); err != nil {
			d.logf("watchpost: recording alert for event %d: %v", ev.ID, err)
		}
	}
	if !ok {
		d.logf("watchpost: alert for %s (%s) not sent: %s", ev.Target, ev.Type, errText)
	}
}

func (d *Dispatcher) logf(format string, args ...any) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}
