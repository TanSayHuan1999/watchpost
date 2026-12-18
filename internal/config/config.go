// Package config loads watchpost's environment configuration.
package config

import (
	"fmt"
	"os"
	"strings"
)

// TargetSeed is one target from the TARGETS env var: a name and the
// health URL to poll.
type TargetSeed struct {
	Name      string
	HealthURL string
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

// ParseTargets parses the TARGETS format: comma-separated name|healthURL
// pairs. An empty string yields no targets (the registry can also be
// populated by earlier boots; watchpost just watches nothing new).
func ParseTargets(s string) ([]TargetSeed, error) {
	var out []TargetSeed
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, url, ok := strings.Cut(part, "|")
		name, url = strings.TrimSpace(name), strings.TrimSpace(url)
		if !ok || name == "" || url == "" {
			return nil, fmt.Errorf("TARGETS entry %q: want name|healthURL", part)
		}
		if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			return nil, fmt.Errorf("TARGETS entry %q: health URL must start with http:// or https://", part)
		}
		if seen[name] {
			return nil, fmt.Errorf("TARGETS entry %q: duplicate target name %q", part, name)
		}
		seen[name] = true
		out = append(out, TargetSeed{Name: name, HealthURL: url})
	}
	return out, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
