# TLS

Rezify can terminate TLS itself. **Never expose it on a public address without TLS.** API keys travel in every request, and Rezify refuses to listen beyond loopback in plain HTTP unless you say a TLS proxy is in front.

## Choose a mode: `REZIFY_TLS_MODE`

### `acme`: automatic certificates (simplest for a single server)

```bash
REZIFY_HTTP_ADDR=:443
REZIFY_TLS_MODE=acme
REZIFY_TLS_DOMAINS=push.example.com
REZIFY_TLS_ACME_ACCEPT_TOS=true          # you accept the CA's terms of service
REZIFY_TLS_ACME_EMAIL=ops@example.com    # optional; expiry notices from the CA
```

- Certificates come from Let's Encrypt. Set `REZIFY_TLS_ACME_DIRECTORY` to use another ACME CA (it must be `https://`).
- Validation uses **TLS-ALPN-01**, so the domain must point at Rezify and Rezify must answer on **port 443**.
- Certificates and the ACME account key are stored **in PostgreSQL, sealed with the master keys**. Every instance shares them, so a second instance does not request a new certificate. `REZIFY_DATABASE_URL` and `REZIFY_MASTER_KEYS` are therefore required.
- Certificates are requested **only for the configured names**. Made-up server names in a TLS handshake cannot spend your CA rate limit.
- With more than about three instances, terminate TLS at your load balancer instead. Each instance renews on its own schedule, and many instances can reach the CA's limits.

### `file`: your own certificate

```bash
REZIFY_HTTP_ADDR=:443
REZIFY_TLS_MODE=file
REZIFY_TLS_CERT_FILE=/etc/rezify/tls/fullchain.pem
REZIFY_TLS_KEY_FILE=/etc/rezify/tls/privkey.pem
```

- **Renewal:** renewed files are picked up within a minute without a restart. Write them atomically (to a temp file, then rename).
- **Broken renewal:** if the new files do not load, Rezify keeps serving the previous certificate and logs an error.

### `off`: TLS ends in front of Rezify (default)

- **On the same machine:** the default `127.0.0.1:8080` is fine, for example behind nginx or Caddy.
- **On a wider address:** a Kubernetes ingress or a load balancer is fine, but you must declare it with `REZIFY_TLS_BEHIND_PROXY=true`. Without it, Rezify refuses to start.
- **gRPC:** Rezify accepts HTTP/2 without TLS (prior knowledge). Configure your proxy to forward gRPC as h2c.

## Policy

- **Protocol:** TLS 1.2 or newer. 1.3 is preferred, and on 1.2 only forward-secret AEAD ciphers are allowed.
- **HTTP/2:** negotiated through ALPN, which gRPC clients need.
- **HSTS:** `Strict-Transport-Security: max-age=63072000` is sent when Rezify terminates TLS. Subdomains are not included, because they may belong to your other services.

## Key rotation

`rezify keys rotate` re-wraps the TLS cache along with provider credentials. See `database-roles.md`.
