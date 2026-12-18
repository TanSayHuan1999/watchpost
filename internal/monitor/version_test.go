package monitor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	const head = "aaaa1111bbbb2222cccc3333dddd4444eeee5555"
	cases := []struct {
		name     string
		deployed string
		head     string
		want     VersionState
	}{
		{"equal full shas", head, head, VersionCurrent},
		{"equal short shas", "abc1234", "abc1234", VersionCurrent},
		{"deployed is a 7-char prefix of head", "aaaa111", head, VersionCurrent},
		{"deployed is a 4-char prefix of head", "aaaa", head, VersionCurrent},
		{"deployed prefix shorter than 4 is not a match", "aaa", head, VersionBehind},
		{"different commits", "ffff0000ffff0000", head, VersionBehind},
		{"deployed longer than head and not equal", head + "99", head, VersionBehind},
		{"case differs only", strings.ToUpper(head), head, VersionCurrent},
		{"whitespace is ignored", "  " + head + " ", head, VersionCurrent},
		{"empty deployed is unknown, not drift", "", head, VersionUnknown},
		{"empty head is unknown, not drift", head, "", VersionUnknown},
		{"both empty", "", "", VersionUnknown},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.deployed, tc.head); got != tc.want {
			t.Errorf("%s: CompareVersions(%q, %q) = %s, want %s", tc.name, tc.deployed, tc.head, got, tc.want)
		}
	}
}

func TestShortSHA(t *testing.T) {
	if got := ShortSHA("aaaa1111bbbb"); got != "aaaa111" {
		t.Fatalf("ShortSHA = %q, want aaaa111", got)
	}
	if got := ShortSHA("abc"); got != "abc" {
		t.Fatalf("ShortSHA(short) = %q, want abc", got)
	}
	if got := ShortSHA(""); got != "" {
		t.Fatalf("ShortSHA(empty) = %q, want empty", got)
	}
}

// TestFetchVersionEndpoints runs both fetchers against stub HTTP
// servers: the version contract ({"commit": ...}) and the GitHub
// commits API ({"sha": ...}, Bearer token when configured).
func TestFetchVersionEndpoints(t *testing.T) {
	ctx := context.Background()
	client := &http.Client{}

	vs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"commit": "abc1234"}`)
	}))
	defer vs.Close()
	sha, err := FetchDeployedCommit(ctx, client, vs.URL)
	if err != nil || sha != "abc1234" {
		t.Fatalf("FetchDeployedCommit = %q, %v", sha, err)
	}

	var gotPath, gotAuth string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		fmt.Fprint(w, `{"sha": "deadbeefcafe"}`)
	}))
	defer gh.Close()

	sha, err = FetchHeadCommit(ctx, client, gh.URL, "owner/repo", "")
	if err != nil || sha != "deadbeefcafe" {
		t.Fatalf("FetchHeadCommit = %q, %v", sha, err)
	}
	if gotPath != "/repos/owner/repo/commits/main" {
		t.Fatalf("GitHub path = %q", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("unauthenticated call sent Authorization %q", gotAuth)
	}
	if _, err = FetchHeadCommit(ctx, client, gh.URL, "owner/repo", "sekret"); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer sekret" {
		t.Fatalf("Authorization = %q, want Bearer sekret", gotAuth)
	}

	// Failure shapes: non-200 and empty commit are errors, never a
	// silently-empty sha that could read as drift.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	if _, err := FetchDeployedCommit(ctx, client, bad.URL); err == nil {
		t.Fatal("FetchDeployedCommit on HTTP 500: expected error")
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"commit": ""}`)
	}))
	defer empty.Close()
	if _, err := FetchDeployedCommit(ctx, client, empty.URL); err == nil {
		t.Fatal("FetchDeployedCommit with empty commit: expected error")
	}
}

// TestOverallStatusVersion pins the stage-3 fold-in: BEHIND is a
// warning (severity 2) that never outranks an outage, loses ties to
// a cert warning, and beats mere UNKNOWN; an unconfigured version
// check contributes nothing.
func TestOverallStatusVersion(t *testing.T) {
	behind := Target{
		Name: "svc", HealthURL: "https://svc.example/healthz", State: StateUp,
		VersionURL: "https://svc.example/version", VersionRepo: "o/svc",
		VersionState: VersionBehind,
	}
	if label, sev := behind.OverallStatus(); label != "BEHIND" || sev != 2 {
		t.Fatalf("behind-only = %s/%d, want BEHIND/2", label, sev)
	}

	down := behind
	down.State = StateDown
	if label, sev := down.OverallStatus(); label != "DOWN" || sev != 3 {
		t.Fatalf("behind+down = %s/%d, want DOWN/3", label, sev)
	}

	expiring := behind
	days := 10
	expiring.CertState, expiring.CertDaysLeft = CertExpiring, &days
	if label, _ := expiring.OverallStatus(); label != "EXPIRING" {
		t.Fatalf("behind+expiring = %s, want EXPIRING (cert wins the warning tie)", label)
	}

	unknownHealth := behind
	unknownHealth.State = StateUnknown
	if label, sev := unknownHealth.OverallStatus(); label != "BEHIND" || sev != 2 {
		t.Fatalf("behind+unknown health = %s/%d, want BEHIND/2", label, sev)
	}

	current := behind
	current.VersionState = VersionCurrent
	if label, sev := current.OverallStatus(); label != "UP" || sev != 0 {
		t.Fatalf("current = %s/%d, want UP/0", label, sev)
	}

	unconfigured := Target{Name: "plain", HealthURL: "https://p.example/healthz", State: StateUp}
	if label, sev := unconfigured.OverallStatus(); label != "UP" || sev != 0 {
		t.Fatalf("unconfigured = %s/%d, want UP/0", label, sev)
	}
}
