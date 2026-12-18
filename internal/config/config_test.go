package config

import "testing"

func TestParseTargets(t *testing.T) {
	targets, err := ParseTargets("settle|https://settle.eveningstack.com/healthz, relayhook|http://127.0.0.1:8080/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 ||
		targets[0] != (TargetSeed{Name: "settle", HealthURL: "https://settle.eveningstack.com/healthz"}) ||
		targets[1] != (TargetSeed{Name: "relayhook", HealthURL: "http://127.0.0.1:8080/healthz"}) {
		t.Fatalf("targets = %+v", targets)
	}
	if got, err := ParseTargets(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: got %v, err %v", got, err)
	}
	for _, bad := range []string{
		"settle",                     // no |
		"|https://x.example/healthz", // no name
		"settle|",                    // no URL
		"settle|ftp://x.example",     // not http(s)
		"a|http://x/1,a|http://x/2",  // duplicate name
	} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("ParseTargets(%q): expected error", bad)
		}
	}
}

// TestParseTargetsVersion pins the stage-3 suffix fields: version=
// and repo= extend an entry in either order and are required
// together; stage-1/2 entries stay valid; malformed forms are
// rejected.
func TestParseTargetsVersion(t *testing.T) {
	targets, err := ParseTargets("settle|https://settle.example/healthz|version=https://settle.example/version|repo=TanSayHuan1999/settle," +
		"relay|https://relay.example/healthz|repo=owner/relay|version=http://relay.example/version," +
		"plain|https://plain.example/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 3 {
		t.Fatalf("targets = %+v", targets)
	}
	if targets[0].VersionURL != "https://settle.example/version" || targets[0].VersionRepo != "TanSayHuan1999/settle" {
		t.Fatalf("settle = %+v", targets[0])
	}
	if targets[1].VersionURL != "http://relay.example/version" || targets[1].VersionRepo != "owner/relay" {
		t.Fatalf("relay = %+v", targets[1])
	}
	if targets[2].VersionURL != "" || targets[2].VersionRepo != "" {
		t.Fatalf("plain = %+v, want no version fields", targets[2])
	}
	for _, bad := range []string{
		"a|http://x/1|version=http://x/v",                   // version without repo
		"a|http://x/1|repo=owner/x",                         // repo without version
		"a|http://x/1|version=ftp://x/v|repo=o/x",           // version not http(s)
		"a|http://x/1|version=http://x/v|repo=noslash",      // repo without slash
		"a|http://x/1|version=http://x/v|repo=a/b/c",        // repo with two slashes
		"a|http://x/1|version=http://x/v|repo=/x",           // empty owner
		"a|http://x/1|version=http://x/v|repo=o/",           // empty name
		"a|http://x/1|version=http://x/v|repo=o/x|repo=o/y", // duplicate suffix
	} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("ParseTargets(%q): expected error", bad)
		}
	}
}

// TestLoadStage3Env pins the stage-3 environment defaults: ntfy
// server and GitHub API base default, the topic and token default
// to unset.
func TestLoadStage3Env(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://localhost/watchpost")
	t.Setenv("TARGETS", "")
	t.Setenv("NTFY_TOPIC", "")
	t.Setenv("NTFY_SERVER", "")
	t.Setenv("GITHUB_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NtfyTopic != "" || cfg.GitHubToken != "" {
		t.Fatalf("topic/token = %q/%q, want both unset", cfg.NtfyTopic, cfg.GitHubToken)
	}
	if cfg.NtfyServer != "https://ntfy.sh" {
		t.Fatalf("NtfyServer = %q, want https://ntfy.sh", cfg.NtfyServer)
	}
	if cfg.GitHubAPIBase != "https://api.github.com" {
		t.Fatalf("GitHubAPIBase = %q, want https://api.github.com", cfg.GitHubAPIBase)
	}

	t.Setenv("NTFY_TOPIC", "watchpost-test-topic")
	t.Setenv("NTFY_SERVER", "https://ntfy.example")
	t.Setenv("GITHUB_API_BASE", "http://127.0.0.1:9/gh")
	t.Setenv("GITHUB_TOKEN", "tok")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NtfyTopic != "watchpost-test-topic" || cfg.NtfyServer != "https://ntfy.example" ||
		cfg.GitHubAPIBase != "http://127.0.0.1:9/gh" || cfg.GitHubToken != "tok" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// TestParseTargetsFreshness pins the stage-2 suffix fields: fresh=
// and max_age= extend an entry in either order, stage-1 entries stay
// valid, and malformed suffixes are rejected.
func TestParseTargetsFreshness(t *testing.T) {
	targets, err := ParseTargets("atlas|https://atlas.example/healthz|fresh=https://atlas.example/fresh|max_age=93600," +
		"settle|https://settle.example/healthz," +
		"relay|https://relay.example/healthz|max_age=3600|fresh=http://relay.example/fresh")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 3 {
		t.Fatalf("targets = %+v", targets)
	}
	if targets[0] != (TargetSeed{Name: "atlas", HealthURL: "https://atlas.example/healthz",
		FreshURL: "https://atlas.example/fresh", FreshMaxAgeSeconds: 93600}) {
		t.Fatalf("atlas = %+v", targets[0])
	}
	if targets[1] != (TargetSeed{Name: "settle", HealthURL: "https://settle.example/healthz"}) {
		t.Fatalf("settle = %+v, want no freshness fields", targets[1])
	}
	if targets[2].FreshURL != "http://relay.example/fresh" || targets[2].FreshMaxAgeSeconds != 3600 {
		t.Fatalf("relay = %+v", targets[2])
	}
	for _, bad := range []string{
		"a|http://x/1|max_age=3600",                    // max_age without fresh
		"a|http://x/1|fresh=ftp://x/f",                 // fresh not http(s)
		"a|http://x/1|fresh=http://x/f|max_age=0",      // max_age not positive
		"a|http://x/1|fresh=http://x/f|max_age=abc",    // max_age not a number
		"a|http://x/1|bogus=1",                         // unknown suffix
		"a|http://x/1|fresh=http://x/f|fresh=http://y", // duplicate suffix
		"a|http://x/1|fresh",                           // suffix without =value
		"a|http://x/1|fresh=",                          // suffix with empty value
	} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("ParseTargets(%q): expected error", bad)
		}
	}
}
