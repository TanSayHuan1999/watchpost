# Stage 2 notes — TLS expiry + backup-freshness checks

Built 2026-12-18. Plan: ninth showcase plan (watchpost — Deploy
Watchdog), stage 2 of 5.

## What was built

- **TLS expiry check** (`internal/monitor/certfresh.go`): for every
  target whose health URL is https, a per-target goroutine re-reads
  the peer certificate's NotAfter hourly (`FetchCertExpiry`: a real
  TLS handshake; the chain is deliberately unverified — the function
  reads the expiry date the server presents, and a broken chain is
  the health check's failure to report). Pure zone logic:
  `CertDaysLeft` (whole days, truncating) and `CertZone` — OK,
  EXPIRING (≤14d), CRITICAL (≤7d), EXPIRED. Every observation lands
  in `cert_checks` and refreshes `cert_days_left` / `cert_state` on
  the target row.
- **Cert alerts fire once per crossing**: the target row carries a
  `cert_alert_level` high-water mark (0 none, 1 ≤14d, 2 ≤7d,
  3 expired). An observation events only when its zone's level beats
  the mark — `cert_expiring` entering ≤14d and again entering ≤7d,
  `cert_expired` at expiry. A better zone (renewal) silently lowers
  the mark, re-arming the thresholds.
- **Backup-freshness check**: `TARGETS` entries gain optional
  `|fresh=<url>` and `|max_age=<seconds>` suffixes (stage-1
  two-field entries unchanged; `max_age` without `fresh` is a
  config error; `fresh` without `max_age` defaults to 93600s =
  26h). The freshness contract: the URL returns
  `{"last_backup_at": "<RFC3339>"}`. Polled every 10 minutes per
  configured target; every poll lands in `freshness_checks`.
  Staleness is judged from the newest timestamp known — this poll's
  on success, otherwise the previously recorded one — so a dead
  freshness endpoint cannot mask a backup ageing out. A target
  whose backup has never been observed is STALE. Transitions event
  both ways: `backup_stale` / `backup_fresh` (pure threshold logic:
  `AssessFreshness`; exactly at the limit is still fresh, a future
  timestamp clamps to age 0).
- **Events gain a `type` column** (`health` for the stage-1
  transitions, the four new types above); `events.from_state` /
  `to_state` carry the vocabulary of the type (cert zones,
  freshness states). `Event.FromState`/`ToState` became plain
  strings in Go for the same reason; the JSON shape is unchanged
  apart from the added `type` field.
- **Dashboard + API**: the target badge is now the worst of the
  three verdicts (`Target.OverallStatus`, a pure function: severity
  0 fine / 1 unknown / 2 warning / 3 bad, ties triaged health →
  freshness → cert), with the components shown separately — health
  badge, `cert: NNd` (amber ≤14d, red ≤7d / "expired"; "—" for
  non-https), `backup: 3h ago` (+ red "· STALE"; "—" when
  unconfigured). `/api/targets` adds the computed `overall_status`;
  migration `002_stage2.sql` is applied at boot after `001`.

## Test evidence

- `go vet ./...` clean, `gofmt` clean, full suite green under
  `-race`, including both integration tests below (run for real,
  not skipped).
- **Unit tests**: cert days/zone table (boundaries at 15/14/8/7
  days, truncation just under 14d, ±1h around expiry, exactly-now),
  alert-level ordering + event-type mapping, freshness age/threshold
  table (exact-limit is fresh, +1s is stale, future timestamp
  clamps), `FormatAge`, `OverallStatus` (11 cases incl. tie-breaks
  and unconfigured components contributing nothing), TARGETS suffix
  parsing (either order, 8 malformed forms rejected), dashboard
  cert/backup cells and `overall_status` in the API.
- **Integration test — cert** (`TestCertChecksAgainstTLSServer`,
  fresh initdb PG16 under /tmp, gated on
  `WATCHPOST_TEST_DATABASE_URL`): a live `httptest` TLS server
  presenting a generated certificate expiring in 10 days. Three
  real `CheckCertOnce` polls → `cert_days_left` 10, state EXPIRING,
  exactly **one** `cert_expiring` event, 3 `cert_checks` rows. Then
  store-level zone walk: ≤7d fires `cert_expiring`→CRITICAL once,
  expiry fires `cert_expired` once, renewal to 90d events nothing
  and re-arms, 10d again fires `cert_expiring` again — final
  sequence exactly `[cert_expiring, cert_expiring, cert_expired,
  cert_expiring]`.
- **Integration test — freshness** (`TestFreshnessChecks`): a
  controllable freshness endpoint (max_age 3600s). Fresh (10m old)
  → FRESH + `backup_fresh`; repeat poll quiet; aged to 2h → STALE +
  `backup_stale`; repeat quiet; new backup (5m old) → FRESH +
  `backup_fresh`. Final sequence exactly `[backup_fresh,
  backup_stale, backup_fresh]`, 5 `freshness_checks` rows.
- **Binary smoke run**: the built binary against the same Postgres
  with two local targets (self-signed HTTPS service, cert 10 days;
  HTTP service, backup 2h old vs 1h limit). Verified live via curl:
  `/api/targets` showed `cert_state EXPIRING, cert_days_left 10,
  overall_status EXPIRING` and `fresh_state STALE,
  overall_status STALE`; `/api/events` carried the `cert_expiring`
  ("TLS certificate expires in 10 days") and `backup_stale` ("last
  backup 2h0m ago, over the 1h0m limit") events; the dashboard
  rendered the `10d` cert cell and the `2h0m ago · STALE` backup
  cell.

## Deviations

- The smoke target's *health* check fails against the local
  self-signed certificate (no IP SANs) — a smoke-rig artifact, not
  a watchpost bug: the cert fetcher reads the expiry regardless
  (that is its job), while health checks keep full verification,
  which the real fleet's Let's Encrypt certificates pass.
- First-ever freshness observation events too (UNKNOWN → FRESH
  fires `backup_fresh`), mirroring the health machine's UNKNOWN →
  UP event rather than silently adopting the state.
- Cert recovery (renewal) writes no event, per the brief's
  fire-on-crossing rule; only the alert mark resets. Freshness
  recovery *does* event (`backup_fresh`), as the brief requires.
- A freshness fetch failure does not itself flip a target STALE;
  the last known backup timestamp keeps ageing and crosses the
  threshold on its own. The failure is recorded on the target row
  (`fresh_error`) and appended to the eventual stale event's
  detail. A never-observed backup is the one exception: it is
  STALE from the first poll, failure or not.
