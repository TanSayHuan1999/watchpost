// Package config loads watchpost's environment configuration.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// TargetSeed is one target from the TARGETS env var: a name, the
// health URL to poll, and — since stage 2 — the optional freshness
// declaration (FreshURL + FreshMaxAgeSeconds; both zero when the
// target declares no freshness check).
type TargetSeed struct {
	Name               string
	HealthURL          string
	FreshURL           string
	FreshMaxAgeSeconds int
}

// Config is everything watchpost needs from the environment.
type Config struct {
	// DatabaseURL is the PostgreSQL DSN. Required: watchpost's state
	// machine, check history and event log all live in Postgres, and
	// there is deliberately no in-memory fallback — a watchdog that
	// forgets everything on restart would fake the history it exists
	// to keep (same reasoning as breakwater).
	DatabaseURL string
	Port        string

	// Targets are seeded into the registry at startup from TARGETS
	// ("settle|https://settle.eveningstack.com/healthz,relayhook|...").
	Targets []TargetSeed
}

func Load() (*Config, error) {
	c := &Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		Port:        envOr("PORT", "8090"),
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required (no in-memory fallback by design — see package doc)")
	}
	targets, err := ParseTargets(os.Getenv("TARGETS"))
	if err != nil {
		return nil, err
	}
	c.Targets = targets
	return c, nil
}

// ParseTargets parses the TARGETS format: comma-separated entries of
// name|healthURL, each optionally followed by |fresh=<url> and
// |max_age=<seconds> suffix fields (stage 2). Stage-1 two-field
// entries stay valid. A fresh URL without max_age is fine here — the
// caller applies the default threshold; max_age without fresh is a
// configuration error (a threshold for a check that does not exist).
// An empty string yields no targets (the registry can also be
// populated by earlier boots; watchpost just watches nothing new).
func ParseTargets(s string) ([]TargetSeed, error) {
	var out []TargetSeed
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		seed, err := parseTarget(part)
		if err != nil {
			return nil, err
		}
		if seen[seed.Name] {
			return nil, fmt.Errorf("TARGETS entry %q: duplicate target name %q", part, seed.Name)
		}
		seen[seed.Name] = true
		out = append(out, seed)
	}
	return out, nil
}

func parseTarget(part string) (TargetSeed, error) {
	fields := strings.Split(part, "|")
	if len(fields) < 2 {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: want name|healthURL", part)
	}
	seed := TargetSeed{
		Name:      strings.TrimSpace(fields[0]),
		HealthURL: strings.TrimSpace(fields[1]),
	}
	if seed.Name == "" || seed.HealthURL == "" {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: want name|healthURL", part)
	}
	if !isHTTPURL(seed.HealthURL) {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: health URL must start with http:// or https://", part)
	}
	seenKeys := map[string]bool{}
	for _, f := range fields[2:] {
		key, val, ok := strings.Cut(f, "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || val == "" {
			return TargetSeed{}, fmt.Errorf("TARGETS entry %q: suffix %q: want key=value", part, f)
		}
		if seenKeys[key] {
			return TargetSeed{}, fmt.Errorf("TARGETS entry %q: duplicate suffix %q", part, key)
		}
		seenKeys[key] = true
		switch key {
		case "fresh":
			if !isHTTPURL(val) {
				return TargetSeed{}, fmt.Errorf("TARGETS entry %q: fresh URL must start with http:// or https://", part)
			}
			seed.FreshURL = val
		case "max_age":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 {
				return TargetSeed{}, fmt.Errorf("TARGETS entry %q: max_age must be a positive number of seconds", part)
			}
			seed.FreshMaxAgeSeconds = n
		default:
			return TargetSeed{}, fmt.Errorf("TARGETS entry %q: unknown suffix %q (want fresh= or max_age=)", part, key)
		}
	}
	if seed.FreshMaxAgeSeconds > 0 && seed.FreshURL == "" {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: max_age requires a fresh= URL", part)
	}
	return seed, nil
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
