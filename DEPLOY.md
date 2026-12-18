# Deploying watchpost on vps-1 — WITHOUT a rebuild

watchpost becomes tenant #9 on vps-1 (Hetzner CX23, 5.222.0.70) at
https://watchpost.eveningstack.com → 127.0.0.1:8089.

**Do NOT redeploy the cloud-init bootstrap for this.** A rebuild
wipes every tenant's database and deletes `/srv/doclens/env` (the
Gemini key, which exists nowhere else). This runbook adds the tenant
surgically over SSH instead: the other apps, their data, and the
doclens key are untouched throughout.

Everything runs from Say Huan's Mac over SSH (the `deploy` user has
NOPASSWD sudo and docker access).

## Live tenant inventory (verify before and after — the rule)

| Port | Tenant |
| --- | --- |
| 8080 | relayhook |
| 8081 | settle |
| 8082 | slotwise |
| 8083 | doclens |
| 8084 | atlas |
| 8085 | buildscope |
| 8086 | modelgate |
| 8087 | breakwater |
| 8088 | travel (family travel hub) |
| 8089 | **watchpost (this deploy)** |

Before any future full-box rebuild, diff this live inventory
against the bootstrap's tenant list, and after a rebuild verify
every subdomain — a tenant missing from the bootstrap is destroyed
silently (that is how buildscope was lost on 2026-12-03).

## Steps reserved for Say Huan

1. **Porkbun**: add A record `watchpost` → `5.222.0.70`, TTL 600
   (same as the existing subdomains). Until DNS resolves, Caddy
   cannot issue the certificate; everything else can be deployed
   first and the site goes live the moment the record propagates.
2. **ntfy app on his phone**: subscribe to the topic the runbook
   generates in step 2 below (the runbook prints it once). The
   topic name is the credential — it is stored only in
   `/srv/watchpost/env` on the box, never committed.

## Pre-flight for staged scripts (standing rule, 2026-12-15)

Before running ANY staged script or cron line that invokes compose
on this box, grep it for (a) a missing `--env-file` on the compose
call and (b) `set -x` anywhere it handles a secret. The commands
below are run interactively from `/srv/watchpost`, where compose
auto-reads the project `.env` for interpolation; any scripted
variant must `cd /srv/watchpost` first or pass `--env-file`
explicitly. (The original Atlas backup cron silently never ran
because of exactly this class of bug — it is why watchpost exists.)

## Runbook (SSH session from the Mac)

```bash
ssh -i ~/Downloads/vps-deploy-key deploy@5.222.0.70

# 1. Clone the stack (public repo, anonymous clone is fine).
#    /srv is root-owned on this box: create + chown first.
sudo mkdir -p /srv/watchpost
sudo chown deploy:deploy /srv/watchpost
git clone https://github.com/TanSayHuan1999/watchpost.git /srv/watchpost
cd /srv/watchpost

# 2. Secrets + config in .env (chmod 600, never committed):
#    - DB_PASSWORD: one random password. Compose interpolation
#      feeds it to BOTH the db container (POSTGRES_PASSWORD) and
#      the app (DATABASE_URL) — see docker-compose.yml.
#    - TARGETS: the production watch list (health + TLS for the 8
#      live tenants; health paths verified per tenant below).
#    The app-level env file gets the ntfy topic: generate a random
#    one and WRITE IT DOWN — subscribe to it in the phone app.
printf 'DB_PASSWORD=%s\n' "$(openssl rand -hex 24)" > .env
cat >> .env <<'EOF'
TARGETS=relayhook|https://relayhook.eveningstack.com/healthz,settle|https://settle.eveningstack.com/healthz,slotwise|https://slotwise.eveningstack.com/healthz,doclens|https://doclens.eveningstack.com/healthz,atlas|https://atlas.eveningstack.com/health/ready,buildscope|https://buildscope.eveningstack.com/healthz,modelgate|https://modelgate.eveningstack.com/healthz,breakwater|https://breakwater.eveningstack.com/healthz
EOF
chmod 600 .env
printf 'NTFY_TOPIC=watchpost-%s\n' "$(openssl rand -hex 8)" > env
chmod 600 env
cat env    # subscribe to this topic in the ntfy app now

# 3. Bring the stack up (db + app on 127.0.0.1:8089 only).
docker compose -f docker-compose.yml -f docker-compose.server.yml up -d --build
curl -s localhost:8089/healthz        # {"ok":true}
curl -s localhost:8089/api/targets    # all 8 tenants seeded

# 4. Route the subdomain (Caddy issues the certificate automatically
#    once DNS resolves). printf to a temp file, not a heredoc over
#    ssh stdin (heredocs have stalled mid-script on this box).
printf '\nwatchpost.eveningstack.com {\n    reverse_proxy 127.0.0.1:8089\n}\n' > /tmp/wp-block.txt
sudo sh -c 'cat /tmp/wp-block.txt >> /etc/caddy/Caddyfile'
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy

# 5. Verify from the outside (after DNS propagates)
curl -s https://watchpost.eveningstack.com/healthz
curl -s https://watchpost.eveningstack.com/api/targets
# Open https://watchpost.eveningstack.com/ — dashboard lists the 8
# tenants; first health verdicts land within ~2 minutes (2 failed
# polls = DOWN, so a healthy fleet settles UP quickly), the first
# cert readings within the hour.
```

## Health paths — verified per tenant (2026-12-18, from the clones)

| Tenant | Health URL path | Verified from |
| --- | --- | --- |
| relayhook | `/healthz` | `relayhook/internal/api/api.go` (`GET /healthz`) |
| settle | `/healthz` | `settle/internal/api/api.go` (`GET /healthz`), README |
| slotwise | `/healthz` | `slotwise/Slotwise/Api/Endpoints.cs` (`MapGet "/healthz"`) |
| doclens | `/healthz` | `doclens/internal/httpapi/httpapi.go` (`GET /healthz`) |
| atlas | `/health/ready` | `atlas/DEPLOY.md` health surface: public `/health/ready` returns only 200 `{"status":"Healthy"}` / 503 — the readiness verdict (the detailed view is loopback-only by design) |
| buildscope | `/healthz` | `buildscope/internal/httpapi/httpapi.go` (`GET /healthz`) |
| modelgate | `/healthz` | `modelgate/internal/httpapi/httpapi.go` (`GET /healthz`) |
| breakwater | `/healthz` | `breakwater/internal/httpapi/httpapi.go` (`GET /healthz`) |

TLS expiry is checked per health-URL host (stage 2), so the 8
subdomains' certificates are covered by the same TARGETS string.

## Follow-ups (deliberately NOT in the launch TARGETS)

- **Atlas backup freshness**: needs a freshness endpoint on Atlas
  returning a timestamp (the `|fresh=<url>|max_age=93600` contract).
  The contract does not exist on Atlas yet — adding it is an Atlas
  change, made separately, then one TARGETS suffix here.
- **Version drift**: no tenant exposes the `{"commit": "<sha>"}`
  contract today (Atlas's `/version` was removed in the 2026-12-15
  security audit, P2-4 — do not re-add it without a fresh security
  decision). Add `|version=…|repo=…` suffixes per tenant if/when a
  tenant gains a safe version endpoint.
- **GITHUB_TOKEN**: only needed once version targets exist;
  unauthenticated GitHub API is fine until then.

## Rollback

```bash
cd /srv/watchpost
docker compose -f docker-compose.yml -f docker-compose.server.yml down
# remove the watchpost block from /etc/caddy/Caddyfile, then
sudo systemctl reload caddy
```

Removing the tenant touches nothing else on the box.

## Notes

- Updates after deploy: `cd /srv/watchpost && git pull && docker
  compose -f docker-compose.yml -f docker-compose.server.yml up -d
  --build` — the DB volume, `.env` and `env` persist.
- Targets are seeded at startup from TARGETS; editing TARGETS in
  `.env` + an app restart reseeds the registry.
- The dashboard at watchpost.eveningstack.com is public, like the
  other tenants' pages — it shows service status only. The one
  secret is the ntfy topic, which lives only in `/srv/watchpost/env`.
