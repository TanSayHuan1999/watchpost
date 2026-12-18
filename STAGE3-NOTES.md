# Stage 3 notes — version drift + ntfy alerts

Built 2026-12-18. Plan: ninth showcase plan (watchpost — Deploy
Watchdog), stage 3 of 5.

## What was built

- **Version-drift check** (`internal/monitor/version.go`): `TARGETS`
  entries gain optional `|version=<url>` and `|repo=<owner/name>`
  suffixes, required together (either alone is a config error;
  stage-1/2 entries unchanged). The version contract: the URL
  returns `{"commit": "<sha>"}`. Every 30 minutes per configured
  target the checker fetches the deployed commit and the head of
  `main` from `{GITHUB_API_BASE}/repos/{repo}/commits/main`
  (`GITHUB_API_BASE` env, default https://api.github.com;
  `GITHUB_TOKEN` env sent as Bearer when set, unauthenticated
  otherwise). Pure comparison (`CompareVersions`): exact match is
  CURRENT; a deployed sha that prefixes the head sha (≥4 chars —
  `git rev-parse --short` output) is CURRENT; anything else is
  BEHIND; an empty side is UNKNOWN, never BEHIND. Every poll lands
  in `version_checks`; the target row carries `deployed_sha`,
  `head_sha`, `version_state`, `version_checked_at`. Events fire
  only on entering BEHIND (`version_drift`) and on returning from
  BEHIND to CURRENT (`version_current`) — repeat polls while
  BEHIND stay silent, and a failed poll flips the verdict to
  UNKNOWN, keeps the last known shas, and events nothing.
- **ntfy alerts** (`internal/monitor/alert.go`): a `Dispatcher`
  wired into the checker receives every recorded event. For
  alert-worthy events — health DOWN and DOWN→UP recovery,
  `cert_expiring`, `cert_expired`, `backup_stale`, `backup_fresh`,
  `version_drift`, `version_current` — it builds a plain-language
  message (`AlertMessage`: Title "watchpost: settle is DOWN", body
  = the event's recorded detail + when) and POSTs it to
  `{NTFY_SERVER}/{NTFY_TOPIC}` (defaults https://ntfy.sh), with
  exactly one retry on failure. Every attempt lands in the new
  `alerts` table (event_id, channel 'ntfy', sent_at, ok, error).
  With `NTFY_TOPIC` unset the dispatcher still runs: no POST is
  made and the row records ok=false, error 'ntfy not configured'.
  Alerting runs after the event is stored and can never block or
  crash checking — a dead ntfy server just produces a failed row.
- **Dashboard + API**: the target row gains a Version cell
  (`current` / `BEHIND` in amber / `unknown` / `—`, with the short
  deployed sha); `OverallStatus` folds BEHIND in as a severity-2
  warning with the lowest tie priority (below health, freshness
  and cert — drift is not an outage, and an EXPIRING cert wins the
  warning tie). `/api/events` events carry `alert_status`
  (`sent` / `failed` / `not_configured`, computed by `LatestEvents`
  from the latest alerts row), and the dashboard events list shows
  the same as an "alert: …" note on the event. Migration
  `003_stage3.sql` is applied at boot after `002`.

## Test evidence

- `go vet ./...` clean, `gofmt` clean, full suite green under
  `-race`, including all three integration tests below (run for
  real against a fresh initdb PostgreSQL 16 under /tmp, gated on
  `WATCHPOST_TEST_DATABASE_URL`).
- **Unit tests**: `CompareVersions` table (equal full/short,
  7-char and 4-char prefix = CURRENT, 3-char prefix = BEHIND,
  drift, case/whitespace normalisation, empty on either side =
  UNKNOWN); both fetchers against httptest stubs (paths, Bearer
  header present only with a token, non-200 and empty-commit are
  errors); `AlertWorthy` mapping (incl. UNKNOWN→UP *not* worthy —
  see deviations); `AlertMessage` titles for all eight cases;
  `NtfySender` against a capturing stub (path/Title/body, one
  retry then success = 2 posts, persistent failure = exactly 2
  posts + error, unconfigured = 0 posts + the exact
  'ntfy not configured' error); `Dispatcher` with a fake recorder
  (sent / not-worthy-skipped / not-configured / dead-server cases);
  `OverallStatus` version cases (BEHIND alone = BEHIND/2, DOWN
  outranks it, EXPIRING wins the tie, CURRENT and unconfigured
  contribute nothing new); TARGETS version-suffix parsing (either
  order, 8 malformed forms rejected) and stage-3 env defaults;
  dashboard version cell + alert notes and `alert_status` in the
  events API.
- **Integration test — drift + alerts**
  (`TestVersionDriftAndAlerts`): a controllable app (health +
  version endpoints), a stub GitHub API (via `GITHUB_API_BASE`)
  and a capturing ntfy server, all against the real store. Match →
  CURRENT, silent; short-sha prefix → CURRENT, silent; drift →
  BEHIND with exactly one `version_drift` event, one captured POST
  ("watchpost: appsvc is BEHIND main") and one ok alerts row;
  repeat poll while BEHIND → no second event or post; health DOWN
  (2 failures) and recovery → two more captured alerts through the
  same dispatcher; deploy catches up → CURRENT, `version_current`,
  fourth alert. Final state: 5 `version_checks` rows, 4 ok alerts
  rows, the drift event carrying `alert_status = sent`.
- **Integration test — not configured**
  (`TestVersionAlertNotConfigured`): same rig with an empty topic.
  Drift fires, zero POSTs reach the stub, the alerts row records
  ok=false / 'ntfy not configured', and the event surfaces
  `alert_status = not_configured`.
- **Integration test — fetch failure**
  (`TestVersionFetchFailureIsUnknown`): the version endpoint
  starts returning 500 → verdict UNKNOWN, last known shas kept, no
  event, no alert, the failed poll recorded with its error; the
  endpoint recovers → CURRENT again, still no version event
  (UNKNOWN→CURRENT is not a `version_current`).
- **Binary smoke run**: the built binary against the same Postgres
  with two stub targets sharing one repo — app1 reporting an old
  commit, app2 reporting a 7-char prefix of head — and no
  NTFY_TOPIC. Verified live via curl: `/api/targets` showed app1
  `version_state BEHIND, overall_status BEHIND` and app2
  `version_state CURRENT`; `/api/events` carried the
  `version_drift` event ("deployed ffff000 is behind main aaaa111
  (testowner/testrepo)") with `alert_status: "not_configured"`;
  the dashboard rendered `BEHIND (ffff000)`, `current (aaaa111)`
  and the `alert: not configured` note; the startup log stated
  plainly that ntfy is not configured.

## Deviations

- A health UNKNOWN→UP transition (the first-ever successful check)
  is **not** alert-worthy: it is the starting state, not a
  recovery. Only DOWN and DOWN→UP alert, matching the brief's
  "health DOWN + recovery UP".
- UNKNOWN→CURRENT writes no `version_current` event (that event
  means "returned from BEHIND"); likewise a first poll landing
  CURRENT adopts the state silently, mirroring stage 2's cert
  renewal behaviour. First poll landing BEHIND *does* fire
  `version_drift` — entering BEHIND is entering BEHIND.
- The sha-prefix rule has a 4-character floor (git's own minimum
  abbreviation): a 1–3 char "prefix" is too ambiguous to call a
  match and reads as BEHIND. Documented in the README contract.
- The stage-1/2 integration setups now also apply migration 003
  (the schema is cumulative and `SeedTargets` writes the stage-3
  columns); no stage-1/2 behaviour changed.
