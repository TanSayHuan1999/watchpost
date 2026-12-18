# Stage 4 notes — deploy prep (deploy pending DNS)

## DEPLOY OUTCOME — 2026-12-18 ~21:31 SGT: LIVE

Executed from Say Huan's Mac over SSH per DEPLOY.md (surgical, no
rebuild). DNS had moved to Cloudflare earlier that evening and the
watchpost A record was added there (the Porkbun step below is
superseded — DNS no longer lives at Porkbun).

- Step 1 clone: OK — repo cloned to /srv/watchpost.
- Step 2 env: OK — .env (random DB_PASSWORD + production TARGETS,
  chmod 600) and env (random NTFY_TOPIC, chmod 600) created on the
  box. Topic value recorded only in /srv/watchpost/env and in the
  deploy report to Say Huan — not in this file.
- Step 3 compose up: OK — image built, db healthy, app up on
  127.0.0.1:8089 only. On-box `curl localhost:8089/healthz` →
  {"ok":true}; `/api/targets` lists all 8 tenants.
- Step 4 Caddy: OK — watchpost block appended, `caddy validate`
  passed, reload done.
- Step 5 external: OK — the runbook's first box-side curl to the
  public name hung during first-hit certificate issuance and was
  interrupted; a re-run with a timeout returned {"ok":true} and
  the targets payload, and `docker ps` shows watchpost-app-1 Up
  (127.0.0.1:8089) and watchpost-db-1 Up (healthy).

Live verification (2026-12-18 13:33 UTC):
- https://watchpost.eveningstack.com/healthz → {"ok":true}
  (certificate issued).
- Dashboard https://watchpost.eveningstack.com/ lists all 8
  tenants, every one UP, uptime 100%, cert readings 74–86 days.
- Spot checks untouched: https://settle.eveningstack.com/healthz
  → {"ok":true} (fresh fetch); atlas checked live by watchpost
  itself at 13:33:02 UTC → UP, HTTP 200, and its public
  /health/ready returned {"status":"Healthy"}.

## Original prep notes (pre-deploy)

Prep done 2026-12-18. **Deploy itself NOT done**: the Porkbun A
record for `watchpost` comes first (Say Huan's step, ~2 minutes),
then the DEPLOY.md runbook executes from the Mac. Nothing in this
stage touched the VPS.

## What was prepared

- **`docker-compose.server.yml`** — breakwater-shaped override:
  db ports closed (`!override []`), app on
  `127.0.0.1:8089:8089` with `PORT: "8089"` set in the override
  environment (the base file's local default is 8090). Secrets via
  `.env` interpolation + `env_file`, nothing hardcoded.
- **Base-compose interpolation verified** (the modelgate/breakwater
  stage-3 bug class): in `docker-compose.yml` BOTH sides already
  interpolate the same variable — db `POSTGRES_PASSWORD:
  ${DB_PASSWORD:-watchpost}` and app `DATABASE_URL:
  postgres://watchpost:${DB_PASSWORD:-watchpost}@db:5432/…`. No
  base fix was needed; checked, not assumed.
- **`DEPLOY.md`** — no-rebuild runbook: clone to /srv/watchpost
  (sudo mkdir/chown first — /srv is root-owned), `.env` with a
  random DB_PASSWORD + the production TARGETS (chmod 600), `env`
  with a generated random NTFY_TOPIC (printed once for the phone
  subscription), compose up on 127.0.0.1:8089, healthz + targets
  checks, Caddy block via printf temp file (not a heredoc over ssh
  stdin), validate + reload, external verification, rollback. It
  also carries the tenant-inventory table (watchpost = #9, ports
  8080–8089) with the diff-before-rebuild rule, and the
  staged-script pre-flight (grep compose calls for a missing
  `--env-file`; grep for `set -x` near secrets).

## Copy-paste for the deploy step

Production TARGETS (health + TLS only at launch — no tenant has a
freshness or version contract yet; see DEPLOY.md follow-ups):

```
TARGETS=relayhook|https://relayhook.eveningstack.com/healthz,settle|https://settle.eveningstack.com/healthz,slotwise|https://slotwise.eveningstack.com/healthz,doclens|https://doclens.eveningstack.com/healthz,atlas|https://atlas.eveningstack.com/health/ready,buildscope|https://buildscope.eveningstack.com/healthz,modelgate|https://modelgate.eveningstack.com/healthz,breakwater|https://breakwater.eveningstack.com/healthz
```

Caddy block (appended to /etc/caddy/Caddyfile by the runbook):

```
watchpost.eveningstack.com {
    reverse_proxy 127.0.0.1:8089
}
```

## Health paths — verified, not guessed (2026-12-18)

Seven tenants expose `GET /healthz`, each confirmed in its local
clone's route registration (relayhook, settle, slotwise — .NET
`MapGet "/healthz"`, doclens, buildscope, modelgate, breakwater).
Atlas is the exception: per `~/workspace/atlas/DEPLOY.md` its
public readiness endpoint is `/health/ready` (200
`{"status":"Healthy"}` / 503, details loopback-only since the
2026-12-15 security audit), so the launch TARGETS use
`https://atlas.eveningstack.com/health/ready`. Full per-tenant
source table is in DEPLOY.md.

## What blocks the deploy step

1. Porkbun A record `watchpost` → `5.222.0.70` (Say Huan only).
2. Nothing else: repo, runbook, Caddy block and TARGETS are ready;
   the ntfy topic is generated on the box during the runbook and
   needs his phone subscription right after.
