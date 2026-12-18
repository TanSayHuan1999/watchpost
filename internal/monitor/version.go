package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Stage 3 adds the slowest check of the three: is the code actually
// running the code that is on main? A deploy that silently did not
// happen — or a box rebuilt from an old bootstrap — leaves a service
// answering health checks happily while running last month's build.
// The version check compares the commit the target reports about
// itself against the head of its GitHub repo's main branch, every
// 30 minutes.

// VersionState is a target's deployed-version verdict.
type VersionState string

const (
	VersionCurrent VersionState = "CURRENT"
	VersionBehind  VersionState = "BEHIND"
	// VersionUnknown means the last poll could not fetch one of the
	// two commits (the version endpoint or the GitHub API failed).
	// It is a statement about the poll, not about the target, and it
	// never events: only entering BEHIND and returning to CURRENT do.
	VersionUnknown VersionState = "UNKNOWN"
)

// DefaultVersionInterval is how often each version-configured target
// is compared against GitHub main.
const DefaultVersionInterval = 30 * time.Minute

// DefaultGitHubAPIBase is the production GitHub API base; tests
// point the checker at a stub instead.
const DefaultGitHubAPIBase = "https://api.github.com"

// minPrefixLen is the shortest deployed sha that may count as a
// short form of the head sha. Git itself never abbreviates below 4;
// anything shorter is too ambiguous to call a match.
const minPrefixLen = 4

// CompareVersions judges a deployed commit against the head of
// main. The deployed sha may be a short form of the head sha (many
// services report `git rev-parse --short HEAD`): a deployed value
// that is a prefix of the head — at least minPrefixLen characters —
// counts as current, as does an exact match. Empty on either side
// means the poll could not fetch it: UNKNOWN, never BEHIND —
// watchpost does not cry drift about a comparison it never made.
func CompareVersions(deployed, head string) VersionState {
	deployed = strings.ToLower(strings.TrimSpace(deployed))
	head = strings.ToLower(strings.TrimSpace(head))
	if deployed == "" || head == "" {
		return VersionUnknown
	}
	if deployed == head {
		return VersionCurrent
	}
	if len(deployed) >= minPrefixLen && strings.HasPrefix(head, deployed) {
		return VersionCurrent
	}
	return VersionBehind
}

// ShortSHA renders a commit sha the way humans quote it: the first
// 7 characters (or the whole string when shorter).
func ShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// VersionResult is one version observation. DeployedSHA/HeadSHA hold
// whatever the poll managed to fetch (either may be empty); Err is
// set when either fetch failed, in which case the verdict is
// UNKNOWN and the previously known shas stay on the target row.
type VersionResult struct {
	At          time.Time
	DeployedSHA string
	HeadSHA     string
	Err         string
}

// versionResponse is the deployed-version contract: the version URL
// returns JSON {"commit": "<sha>"} — the commit the running build
// was made from, full or short.
type versionResponse struct {
	Commit string `json:"commit"`
}

// FetchDeployedCommit reads one version URL per the contract above.
// A non-200 status, malformed JSON or an empty commit is an error.
func FetchDeployedCommit(ctx context.Context, client *http.Client, versionURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, versionURL, nil)
	if err != nil {
		return "", fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("User-Agent", "watchpost/0.3 (+version check)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("version URL returned HTTP %d", resp.StatusCode)
	}
	var body versionResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("decoding version response: %w", err)
	}
	if strings.TrimSpace(body.Commit) == "" {
		return "", fmt.Errorf("version response has no commit")
	}
	return body.Commit, nil
}

// commitResponse is the slice of the GitHub commits API watchpost
// reads: the head commit's sha.
type commitResponse struct {
	SHA string `json:"sha"`
}

// FetchHeadCommit returns the head sha of repo's main branch from
// the GitHub API at apiBase. The token is optional: unauthenticated
// calls work (at the anonymous rate limit); when set it is sent as
// a Bearer token.
func FetchHeadCommit(ctx context.Context, client *http.Client, apiBase, repo, token string) (string, error) {
	url := strings.TrimSuffix(apiBase, "/") + "/repos/" + repo + "/commits/main"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("User-Agent", "watchpost/0.3 (+version check)")
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
	var body commitResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("decoding GitHub response: %w", err)
	}
	if strings.TrimSpace(body.SHA) == "" {
		return "", fmt.Errorf("GitHub response has no sha")
	}
	return body.SHA, nil
}

func (c *Checker) deployedCommit(ctx context.Context, versionURL string) (string, error) {
	if c.DeployedCommit != nil {
		return c.DeployedCommit(ctx, versionURL)
	}
	return FetchDeployedCommit(ctx, c.httpClient(), versionURL)
}

func (c *Checker) headCommit(ctx context.Context, repo string) (string, error) {
	if c.HeadCommit != nil {
		return c.HeadCommit(ctx, repo)
	}
	base := c.GitHubAPIBase
	if base == "" {
		base = DefaultGitHubAPIBase
	}
	return FetchHeadCommit(ctx, c.httpClient(), base, repo, c.GitHubToken)
}

// CheckVersionOnce polls t's version URL and its repo's main head
// right now and records the verdict, with the same error contract
// as the other Once methods: a failed fetch is data (VersionResult
// .Err), a non-nil error means the verdict could not be recorded.
func (c *Checker) CheckVersionOnce(ctx context.Context, t Target) (VersionResult, error) {
	res := VersionResult{At: time.Now()}
	var errs []string
	deployed, err := c.deployedCommit(ctx, t.VersionURL)
	if err != nil {
		errs = append(errs, "deployed: "+err.Error())
	} else {
		res.DeployedSHA = deployed
	}
	head, err := c.headCommit(ctx, t.VersionRepo)
	if err != nil {
		errs = append(errs, "github: "+err.Error())
	} else {
		res.HeadSHA = head
	}
	if len(errs) > 0 {
		res.Err = strings.Join(errs, "; ")
	}
	ev, err := c.Store.RecordVersionResult(ctx, t.ID, res)
	if err != nil {
		return res, fmt.Errorf("recording version result: %w", err)
	}
	if ev != nil {
		c.logf("watchpost: %s %s (%s)", t.Name, ev.Type, ev.Detail)
		c.dispatch(ctx, ev)
	}
	return res, nil
}

func (c *Checker) versionLoop(ctx context.Context, t Target) {
	interval := c.VersionInterval
	if interval <= 0 {
		interval = DefaultVersionInterval
	}
	c.versionCheck(ctx, t)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.versionCheck(ctx, t)
		}
	}
}

func (c *Checker) versionCheck(ctx context.Context, t Target) {
	if _, err := c.CheckVersionOnce(ctx, t); err != nil {
		c.logf("watchpost: version check %s: %v", t.Name, err)
	}
}
