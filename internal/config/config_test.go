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
