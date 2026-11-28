# One-host deployment behind a Cloudflare Tunnel

Runs Rezify, PostgreSQL, Redis and nginx with Docker Compose on one machine (the Kali node),
reachable at `https://rezify.arifahammedreza.com.bd` through the Cloudflare Tunnel already
running there in host network mode.

| Path | Served by |
|---|---|
| `/` and `/docs/…` | the marketing site and documentation (`site/`, static) |
| `/app/…` | the dashboard (built with `REZIFY_DASHBOARD_BASE=/app/`) |
| `/v1/…`, `/rezify.v1.*`, `/healthz`, `/readyz` | the Rezify API (what the SDKs call) |

Only nginx is published, on `127.0.0.1:8095`. PostgreSQL and Redis have no published ports.

## Deploy or update

```bash
deploy/kali/deploy.sh            # build, copy to arise-kali:~/rezify-deploy, restart
SKIP_SITE=1 deploy/kali/deploy.sh   # keep the site already on the host
```

The first run makes every secret on the host (`~/rezify-deploy/.env`: database and Redis
passwords, the master key) and the dashboard owner (`~/rezify-deploy/owner.txt`). Neither
file leaves the host. Back up `.env`: without the master key, stored provider credentials
cannot be opened.

## Cloudflare (once)

Zero Trust → Networks → Tunnels → the existing tunnel → Public hostnames → Add:

- Subdomain `rezify`, domain `arifahammedreza.com.bd`, path empty
- Service: `HTTP`, URL `localhost:8095`

Rezify trusts the visitor address nginx passes on (`CF-Connecting-IP`), because nothing but
the tunnel can reach `127.0.0.1:8095`.

## Operate

```bash
ssh arise-kali 'cd ~/rezify-deploy && docker compose ps'
ssh arise-kali 'cd ~/rezify-deploy && docker compose logs -f rezify'
```

Data lives in the Docker volumes `rezify_db` and `rezify_redis`.
