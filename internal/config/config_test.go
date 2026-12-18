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
