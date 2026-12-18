package monitor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAlertWorthy(t *testing.T) {
	health := func(from, to State) *Event {
		return &Event{Type: EventHealth, FromState: string(from), ToState: string(to)}
	}
	cases := []struct {
		name string
		ev   *Event
		want bool
	}{
		{"health down", health(StateUp, StateDown), true},
		{"health down from unknown", health(StateUnknown, StateDown), true},
		{"health recovery", health(StateDown, StateUp), true},
		{"first sighting is not an alert", health(StateUnknown, StateUp), false},
		{"cert expiring", &Event{Type: EventCertExpiring}, true},
		{"cert expired", &Event{Type: EventCertExpired}, true},
		{"backup stale", &Event{Type: EventBackupStale}, true},
		{"backup fresh", &Event{Type: EventBackupFresh}, true},
		{"version drift", &Event{Type: EventVersionDrift}, true},
		{"version current", &Event{Type: EventVersionCurrent}, true},
		{"unknown type", &Event{Type: "something_else"}, false},
	}
	for _, tc := range cases {
		if got := AlertWorthy(tc.ev); got != tc.want {
			t.Errorf("%s: AlertWorthy = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAlertMessage(t *testing.T) {
	at := time.Date(2026, 12, 18, 15, 4, 0, 0, time.UTC)
	cases := []struct {
		ev        *Event
		wantTitle string
	}{
		{&Event{Target: "settle", Type: EventHealth, FromState: "UP", ToState: "DOWN", At: at, Detail: "health check failed"},
			"watchpost: settle is DOWN"},
		{&Event{Target: "settle", Type: EventHealth, FromState: "DOWN", ToState: "UP", At: at, Detail: "health check ok"},
			"watchpost: settle is back UP"},
		{&Event{Target: "settle", Type: EventCertExpiring, At: at, Detail: "TLS certificate expires in 10 days"},
			"watchpost: settle certificate expiring"},
		{&Event{Target: "settle", Type: EventCertExpired, At: at, Detail: "TLS certificate expired"},
			"watchpost: settle certificate EXPIRED"},
		{&Event{Target: "atlas", Type: EventBackupStale, At: at, Detail: "last backup 30h0m ago"},
			"watchpost: atlas backup is STALE"},
		{&Event{Target: "atlas", Type: EventBackupFresh, At: at, Detail: "last backup 5m ago"},
			"watchpost: atlas backup is fresh again"},
		{&Event{Target: "settle", Type: EventVersionDrift, At: at, Detail: "deployed aaaa111 is behind main bbbb222"},
			"watchpost: settle is BEHIND main"},
		{&Event{Target: "settle", Type: EventVersionCurrent, At: at, Detail: "deployed matches main"},
			"watchpost: settle is current again"},
	}
	for _, tc := range cases {
		title, body := AlertMessage(tc.ev)
		if title != tc.wantTitle {
			t.Errorf("title = %q, want %q", title, tc.wantTitle)
		}
		if !strings.Contains(body, tc.ev.Detail) || !strings.Contains(body, "2026-12-18 15:04 UTC") {
			t.Errorf("body = %q, want the detail and the time", body)
		}
	}
}

// ntfyCapture is a stub ntfy server recording what it receives.
type ntfyCapture struct {
	posts  atomic.Int32
	path   atomic.Value // string
	title  atomic.Value // string
	body   atomic.Value // string
	failOn atomic.Int32 // number of initial posts to answer 500
}

func (c *ntfyCapture) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := c.posts.Add(1)
		b, _ := io.ReadAll(r.Body)
		c.path.Store(r.URL.Path)
		c.title.Store(r.Header.Get("Title"))
		c.body.Store(string(b))
		if int(n) <= int(c.failOn.Load()) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func TestNtfySender(t *testing.T) {
	ctx := context.Background()

	cap := &ntfyCapture{}
	srv := httptest.NewServer(cap.handler())
	defer srv.Close()

	s := &NtfySender{Server: srv.URL, Topic: "wp-topic-xyz"}
	if err := s.Send(ctx, "watchpost: settle is DOWN", "some detail"); err != nil {
		t.Fatal(err)
	}
	if cap.posts.Load() != 1 {
		t.Fatalf("posts = %d, want 1", cap.posts.Load())
	}
	if got := cap.path.Load(); got != "/wp-topic-xyz" {
		t.Fatalf("path = %v, want /wp-topic-xyz", got)
	}
	if got := cap.title.Load(); got != "watchpost: settle is DOWN" {
		t.Fatalf("Title header = %v", got)
	}
	if got := cap.body.Load(); got != "some detail" {
		t.Fatalf("body = %v", got)
	}

	// One retry: first post fails, second succeeds.
	cap2 := &ntfyCapture{}
	cap2.failOn.Store(1)
	srv2 := httptest.NewServer(cap2.handler())
	defer srv2.Close()
	s2 := &NtfySender{Server: srv2.URL, Topic: "t"}
	if err := s2.Send(ctx, "t", "b"); err != nil {
		t.Fatalf("Send with one transient failure: %v", err)
	}
	if cap2.posts.Load() != 2 {
		t.Fatalf("posts = %d, want 2 (initial + one retry)", cap2.posts.Load())
	}

	// Persistent failure: exactly two attempts, then an error.
	cap3 := &ntfyCapture{}
	cap3.failOn.Store(99)
	srv3 := httptest.NewServer(cap3.handler())
	defer srv3.Close()
	s3 := &NtfySender{Server: srv3.URL, Topic: "t"}
	if err := s3.Send(ctx, "t", "b"); err == nil {
		t.Fatal("Send against always-500 ntfy: expected error")
	}
	if cap3.posts.Load() != 2 {
		t.Fatalf("posts = %d, want 2 (no third attempt)", cap3.posts.Load())
	}

	// Unconfigured: nothing is posted, and the error is the exact
	// text recorded in the alerts table.
	s4 := &NtfySender{Server: srv.URL, Topic: ""}
	if err := s4.Send(ctx, "t", "b"); !errors.Is(err, errNotConfigured) || err.Error() != ErrNtfyNotConfigured {
		t.Fatalf("unconfigured Send error = %v, want %q", err, ErrNtfyNotConfigured)
	}
	if cap.posts.Load() != 1 {
		t.Fatalf("unconfigured Send posted anyway: posts = %d", cap.posts.Load())
	}
}

type fakeRecorder struct {
	calls []recordedAlert
}

type recordedAlert struct {
	eventID int64
	channel string
	ok      bool
	errText string
}

func (f *fakeRecorder) RecordAlert(_ context.Context, eventID int64, channel string, ok bool, errText string) error {
	f.calls = append(f.calls, recordedAlert{eventID, channel, ok, errText})
	return nil
}

func TestDispatcher(t *testing.T) {
	ctx := context.Background()
	cap := &ntfyCapture{}
	srv := httptest.NewServer(cap.handler())
	defer srv.Close()

	rec := &fakeRecorder{}
	d := &Dispatcher{Sender: &NtfySender{Server: srv.URL, Topic: "t"}, Recorder: rec}

	down := &Event{ID: 7, Target: "settle", Type: EventHealth,
		FromState: "UP", ToState: "DOWN", At: time.Now(), Detail: "health check failed"}
	d.Dispatch(ctx, down)
	if len(rec.calls) != 1 || rec.calls[0].eventID != 7 || !rec.calls[0].ok || rec.calls[0].channel != AlertChannelNtfy {
		t.Fatalf("recorded = %+v, want one ok ntfy alert for event 7", rec.calls)
	}
	if cap.posts.Load() != 1 {
		t.Fatalf("posts = %d, want 1", cap.posts.Load())
	}

	// Not alert-worthy: no post, no row.
	first := &Event{ID: 8, Target: "settle", Type: EventHealth,
		FromState: "UNKNOWN", ToState: "UP", At: time.Now(), Detail: "health check ok"}
	d.Dispatch(ctx, first)
	if len(rec.calls) != 1 || cap.posts.Load() != 1 {
		t.Fatalf("non-worthy event dispatched: calls=%v posts=%d", rec.calls, cap.posts.Load())
	}

	// Unconfigured topic: no post, but the attempt is recorded with
	// the honest error text.
	rec2 := &fakeRecorder{}
	d2 := &Dispatcher{Sender: &NtfySender{Server: srv.URL, Topic: ""}, Recorder: rec2}
	d2.Dispatch(ctx, down)
	if len(rec2.calls) != 1 || rec2.calls[0].ok || rec2.calls[0].errText != ErrNtfyNotConfigured {
		t.Fatalf("unconfigured recorded = %+v, want ok=false %q", rec2.calls, ErrNtfyNotConfigured)
	}
	if cap.posts.Load() != 1 {
		t.Fatalf("unconfigured dispatch posted: posts = %d", cap.posts.Load())
	}

	// A dead ntfy server never makes Dispatch fail or panic: the
	// failure is simply recorded.
	rec3 := &fakeRecorder{}
	d3 := &Dispatcher{Sender: &NtfySender{Server: "http://127.0.0.1:1", Topic: "t"}, Recorder: rec3}
	d3.Dispatch(ctx, down)
	if len(rec3.calls) != 1 || rec3.calls[0].ok || rec3.calls[0].errText == "" {
		t.Fatalf("failed send recorded = %+v, want ok=false with an error", rec3.calls)
	}
}
