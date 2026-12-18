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
// target declares no freshness check). Stage 3 adds the optional
// version declaration (VersionURL + VersionRepo; both empty when
// the target declares no version check).
type TargetSeed struct {
	Name               string
	HealthURL          string
	FreshURL           string
	FreshMaxAgeSeconds int
	VersionURL         string
	VersionRepo        string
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

	// NtfyTopic is the ntfy topic alerts are published to (stage 3).
	// Empty means alerting is unconfigured: attempts are still
	// recorded, as 'ntfy not configured', never silently dropped.
	NtfyTopic string
	// NtfyServer is the ntfy server base URL (NTFY_SERVER).
	NtfyServer string
	// GitHubAPIBase is the GitHub API base for version checks
	// (GITHUB_API_BASE); tests point it at a stub.
	GitHubAPIBase string
	// GitHubToken, when set, is sent as a Bearer token on GitHub API
	// calls (GITHUB_TOKEN). Unauthenticated calls work; the token
	// only raises the rate limit.
	GitHubToken string
}

func Load() (*Config, error) {
	c := &Config{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		Port:          envOr("PORT", "8090"),
		NtfyTopic:     os.Getenv("NTFY_TOPIC"),
		NtfyServer:    envOr("NTFY_SERVER", "https://ntfy.sh"),
		GitHubAPIBase: envOr("GITHUB_API_BASE", "https://api.github.com"),
		GitHubToken:   os.Getenv("GITHUB_TOKEN"),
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
// name|healthURL, each optionally followed by suffix fields —
// |fresh=<url> and |max_age=<seconds> (stage 2), |version=<url> and
// |repo=<owner/name> (stage 3). Stage-1 two-field entries stay
// valid. A fresh URL without max_age is fine here — the caller
// applies the default threshold; max_age without fresh is a
// configuration error (a threshold for a check that does not exist),
// and so are version without repo and repo without version (the
// drift check needs both ends of the comparison).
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
		case "version":
			if !isHTTPURL(val) {
				return TargetSeed{}, fmt.Errorf("TARGETS entry %q: version URL must start with http:// or https://", part)
			}
			seed.VersionURL = val
		case "repo":
			if !isRepoSlug(val) {
				return TargetSeed{}, fmt.Errorf("TARGETS entry %q: repo must look like owner/name", part)
			}
			seed.VersionRepo = val
		default:
			return TargetSeed{}, fmt.Errorf("TARGETS entry %q: unknown suffix %q (want fresh=, max_age=, version= or repo=)", part, key)
		}
	}
	if seed.FreshMaxAgeSeconds > 0 && seed.FreshURL == "" {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: max_age requires a fresh= URL", part)
	}
	if (seed.VersionURL == "") != (seed.VersionRepo == "") {
		return TargetSeed{}, fmt.Errorf("TARGETS entry %q: version= and repo= are required together", part)
	}
	return seed, nil
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// isRepoSlug reports whether s looks like a GitHub "owner/name"
// slug: exactly one slash, both sides non-empty, no whitespace.
func isRepoSlug(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" &&
		!strings.Contains(name, "/") && !strings.ContainsAny(s, " \t")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
