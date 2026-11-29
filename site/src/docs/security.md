# Security

Rezify holds your push service keys and reaches your users' phones, so it treats both as secrets from the first line of code. This page summarises the security model.

## Tenant isolation

- Every row that belongs to an environment carries its `env_id`, and PostgreSQL **row-level security** (forced, so even the table owner is subject to it) limits every query to the environment it runs for.
- Rezify runs as a database role that **owns nothing**. It refuses to start as a superuser, as a role that bypasses row-level security, or as a role that can create objects. A single SQL injection could therefore not switch off isolation or erase the audit log.
- A test checks every environment table for its policy and grants.

## Secrets at rest

- **Envelope encryption:** provider credentials, webhook secrets, identity-verification secrets, TOTP secrets and the TLS cache are sealed with AES-256-GCM data keys, wrapped by versioned master keys, with the row bound in as additional data.
- **Rotation:** add a new master key, restart, run `rezify keys rotate` until it reports 0, then remove the old key. No downtime.
- **API keys** are stored as SHA-256 hashes and shown once. Test keys cannot reach production.

## Secrets in transit and in logs

- TLS 1.2 or newer (1.3 preferred), AEAD ciphers only, HSTS. Rezify refuses to listen on a public address without TLS or a declared TLS proxy.
- Secrets never appear in logs, errors, metrics or API responses. Error messages do not reveal whether an id exists. Access logs drop query strings and hide user ids in paths.

## Apps and users

- Apps carry only a public key. A user's identity is proven by an HMAC computed by your backend, so nobody can register a phone as someone else.
- Anonymous callers cannot detach a signed-in user's device.

## Dashboard

- Passwords hashed with Argon2id, with bounded concurrency so a login flood cannot exhaust memory.
- `__Host-` session cookies (HttpOnly, Secure, SameSite) plus a CSRF token on every call.
- Single-use TOTP codes, optionally required for everyone.
- A permission level on every call, with a test that calls every procedure as every role.
- A strict Content Security Policy, `X-Frame-Options: DENY` and no third-party scripts.

## Outbound requests

Webhooks and UnifiedPush servers are reached through an egress guard that refuses loopback, private, link-local, cloud metadata and other reserved addresses, checked on the address actually dialled. Redirects are never followed.

## Abuse limits

Rate limits per address, per key, per failed login and per push token; refused calls get 429 with `Retry-After`. Behind a proxy, client addresses are taken only from proxies you trust.

## Audit

Every sensitive change (keys, credentials, members, roles, webhooks, approvals, sign-ins) is written to an append-only audit log that the runtime role can insert into but never change.

## Supply chain

Pinned build actions, a cooldown on new dependencies, vulnerability scanning on every change, signed releases and an SBOM. Every phase of development passes an internal security review and an independent one.
