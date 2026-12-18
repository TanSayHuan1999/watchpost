package monitor

import (
	"testing"
	"time"
)

func TestCertDaysLeftAndZone(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		notAfter time.Time
		wantDays int
		wantZone CertState
	}{
		{"far future", now.Add(90 * 24 * time.Hour), 90, CertOK},
		{"15 days is still OK", now.Add(15 * 24 * time.Hour), 15, CertOK},
		{"14 days enters the warn zone", now.Add(14 * 24 * time.Hour), 14, CertExpiring},
		{"just under 14 days truncates to 13", now.Add(14*24*time.Hour - time.Hour), 13, CertExpiring},
		{"8 days still warn zone", now.Add(8 * 24 * time.Hour), 8, CertExpiring},
		{"7 days enters the critical zone", now.Add(7 * 24 * time.Hour), 7, CertCritical},
		{"one hour left is 0 days, critical", now.Add(time.Hour), 0, CertCritical},
		{"one hour past is expired, 0 days", now.Add(-time.Hour), 0, CertExpired},
		{"25 hours past truncates toward zero", now.Add(-25 * time.Hour), -1, CertExpired},
		{"exactly now is expired", now, 0, CertExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CertDaysLeft(now, tc.notAfter); got != tc.wantDays {
				t.Fatalf("CertDaysLeft = %d, want %d", got, tc.wantDays)
			}
			if got := CertZone(now, tc.notAfter); got != tc.wantZone {
				t.Fatalf("CertZone = %s, want %s", got, tc.wantZone)
			}
		})
	}
}

func TestCertAlertLevelsAndEventTypes(t *testing.T) {
	cases := []struct {
		zone      CertState
		wantLevel int
		wantType  string
	}{
		{CertOK, 0, ""},
		{CertExpiring, 1, EventCertExpiring},
		{CertCritical, 2, EventCertExpiring},
		{CertExpired, 3, EventCertExpired},
	}
	for _, tc := range cases {
		if got := tc.zone.AlertLevel(); got != tc.wantLevel {
			t.Errorf("%s.AlertLevel = %d, want %d", tc.zone, got, tc.wantLevel)
		}
		if got := tc.zone.EventType(); got != tc.wantType {
			t.Errorf("%s.EventType = %q, want %q", tc.zone, got, tc.wantType)
		}
	}
	// Levels must strictly increase as the zone worsens — the store's
	// high-water-mark logic depends on it.
	if !(CertOK.AlertLevel() < CertExpiring.AlertLevel() &&
		CertExpiring.AlertLevel() < CertCritical.AlertLevel() &&
		CertCritical.AlertLevel() < CertExpired.AlertLevel()) {
		t.Fatal("alert levels are not strictly increasing")
	}
}

func TestAssessFreshness(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	maxAge := 26 * time.Hour
	cases := []struct {
		name       string
		lastBackup time.Time
		wantAge    time.Duration
		wantStale  bool
	}{
		{"just backed up", now, 0, false},
		{"an hour old", now.Add(-time.Hour), time.Hour, false},
		{"exactly at the limit is still fresh", now.Add(-maxAge), maxAge, false},
		{"one second over is stale", now.Add(-maxAge - time.Second), maxAge + time.Second, true},
		{"days old", now.Add(-72 * time.Hour), 72 * time.Hour, true},
		{"future timestamp clamps to zero (clock skew)", now.Add(time.Hour), 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			age, stale := AssessFreshness(now, tc.lastBackup, maxAge)
			if age != tc.wantAge || stale != tc.wantStale {
				t.Fatalf("AssessFreshness = (%v, %v), want (%v, %v)", age, stale, tc.wantAge, tc.wantStale)
			}
		})
	}
}

func TestFormatAge(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{30 * time.Second, "30s"},
		{5 * time.Minute, "5m"},
		{59 * time.Minute, "59m"},
		{time.Hour, "1h0m"},
		{3*time.Hour + 12*time.Minute, "3h12m"},
		{24 * time.Hour, "1d0h"},
		{50 * time.Hour, "2d2h"},
		{-time.Hour, "0s"},
	}
	for _, tc := range cases {
		if got := FormatAge(tc.d); got != tc.want {
			t.Errorf("FormatAge(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestOverallStatus(t *testing.T) {
	days := 10
	cases := []struct {
		name         string
		target       Target
		wantLabel    string
		wantSeverity int
	}{
		{"healthy and nothing else", Target{State: StateUp, HealthURL: "http://x/healthz"}, "UP", 0},
		{"nothing checked yet", Target{State: StateUnknown, HealthURL: "http://x/healthz"}, "UNKNOWN", 1},
		{"health down", Target{State: StateDown, HealthURL: "http://x/healthz"}, "DOWN", 3},
		{"cert expiring warns over healthy", Target{State: StateUp, HealthURL: "https://x/healthz",
			CertState: CertExpiring, CertDaysLeft: &days}, "EXPIRING", 2},
		{"stale backup is bad", Target{State: StateUp, HealthURL: "https://x/healthz",
			FreshURL: "https://x/fresh", FreshState: FreshStale}, "STALE", 3},
		{"down beats stale on the tie (health triages first)", Target{State: StateDown, HealthURL: "https://x/healthz",
			FreshURL: "https://x/fresh", FreshState: FreshStale}, "DOWN", 3},
		{"stale beats expired cert on the tie", Target{State: StateUp, HealthURL: "https://x/healthz",
			CertState: CertExpired, FreshURL: "https://x/fresh", FreshState: FreshStale}, "STALE", 3},
		{"expired cert alone is bad", Target{State: StateUp, HealthURL: "https://x/healthz",
			CertState: CertExpired}, "EXPIRED", 3},
		{"unconfigured freshness contributes nothing", Target{State: StateUp, HealthURL: "http://x/healthz",
			FreshState: FreshStale}, "UP", 0}, // FreshState set but no FreshURL: ignored
		{"unchecked https cert contributes nothing", Target{State: StateUp, HealthURL: "https://x/healthz"}, "UP", 0},
		{"unknown freshness drags a healthy target to unknown", Target{State: StateUp, HealthURL: "http://x/healthz",
			FreshURL: "http://x/fresh"}, "UNKNOWN", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			label, severity := tc.target.OverallStatus()
			if label != tc.wantLabel || severity != tc.wantSeverity {
				t.Fatalf("OverallStatus = (%q, %d), want (%q, %d)", label, severity, tc.wantLabel, tc.wantSeverity)
			}
		})
	}
}
