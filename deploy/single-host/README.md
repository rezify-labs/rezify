# One-host deployment behind a Cloudflare Tunnel

Runs Rezify, PostgreSQL, Redis and nginx with Docker Compose on one machine you reach over
SSH, published at a hostname of yours (here `rezify.example.com`) through a Cloudflare Tunnel
running on that machine in host network mode.

**Another proxy instead of Cloudflare:** `nginx.conf` takes the visitor's address from
`CF-Connecting-IP`, which only Cloudflare sets reliably. Behind Caddy, Traefik or another
nginx, a client could send that header itself and escape every per-address rate limit. Change
the two `real_ip` lines to `real_ip_header X-Forwarded-For;` and `set_real_ip_from` your
proxy's address before you go live.

| Path | Served by |
|---|---|
| `/` and `/docs/…` | the marketing site and documentation (`site/`, static) |
| `/app/…` | the dashboard (built with `REZIFY_DASHBOARD_BASE=/app/`) |
| `/v1/…`, `/rezify.v1.*`, `/healthz`, `/readyz` | the Rezify API (what the SDKs call) |

Only nginx is published, on `127.0.0.1:8095`. PostgreSQL and Redis have no published ports.

## Deploy or update

```bash
deploy/single-host/deploy.sh my-server            # build, copy to my-server:~/rezify-deploy, restart
SKIP_SITE=1 deploy/single-host/deploy.sh my-server   # keep the site already on the host
```

Set `REZIFY_OWNER_EMAIL` for the first run to choose the dashboard owner's email (default `owner@rezify.local`). The first run makes every secret on the host (letters and digits only; the Redis password is written into a quoted config line, so a hand-set one must not contain `"` or `\`) (`~/rezify-deploy/.env`: database and Redis
passwords, the master key) and the dashboard owner (`~/rezify-deploy/owner.txt`). Neither
file leaves the host. Back up `.env`: without the master key, stored provider credentials
cannot be opened.

## Cloudflare (once)

Zero Trust → Networks → Tunnels → your tunnel → Public hostnames → Add:

- Subdomain `rezify`, your domain (`example.com`), path empty
- Service: `HTTP`, URL `localhost:8095`

Rezify trusts the visitor address nginx passes on (`CF-Connecting-IP`), because nothing but
the tunnel can reach `127.0.0.1:8095`.

## Operate

```bash
ssh my-server 'cd ~/rezify-deploy && docker compose ps'
ssh my-server 'cd ~/rezify-deploy && docker compose logs -f rezify'
```

Data lives in the Docker volumes `rezify_db` and `rezify_redis`.

## Same origin for site and dashboard

The site (`/`) and the dashboard (`/app/`) share one origin. A script running on the site
could read the dashboard's CSRF token from `sessionStorage` in the same tab, so only serve the
project's own static site there. If you add anything else to `/`, give the dashboard a
hostname of its own.

