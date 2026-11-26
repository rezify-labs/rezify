# Database roles

Rezify uses two PostgreSQL roles. **Never run Rezify as the role that owns its tables.**

| Role | Used by | Can do |
|---|---|---|
| Owner (e.g. `rezify_owner`) | `rezify migrate` only, via `REZIFY_MIGRATION_DATABASE_URL` | Create and alter tables |
| Runtime (e.g. `rezify`, a member of `rezify_runtime`) | `rezify serve` and every other command, via `REZIFY_DATABASE_URL` | Read and write rows, and only append to `audit_log` |

## Why

A table owner can disable row-level security and drop triggers. If the application ran as the owner, a single SQL injection could make one tenant read another's data, or erase the audit trail. The runtime role owns nothing, so neither is possible for it. Rezify refuses to start when the runtime role:

- is a superuser,
- has `BYPASSRLS`,
- owns (or inherits ownership of) any table, or
- can create objects in any schema. On PostgreSQL 14 and older (and databases upgraded from them) everyone may create in `public` by default; run `REVOKE CREATE ON SCHEMA public FROM PUBLIC;` as the owner. A role that can create functions could plant one that owner-run code calls by mistake.

## Setup

Run once as a PostgreSQL superuser, then pick strong passwords:

```sql
CREATE ROLE rezify_owner   LOGIN PASSWORD '...' NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify_runtime NOLOGIN           NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify         LOGIN PASSWORD '...' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime;
CREATE DATABASE rezify OWNER rezify_owner;
```

Then apply the migrations, which grant `rezify_runtime` exactly what it needs:

```bash
REZIFY_MIGRATION_DATABASE_URL=postgres://rezify_owner:...@db/rezify rezify migrate
REZIFY_DATABASE_URL=postgres://rezify:...@db/rezify rezify serve
```

Migrations fail with a clear message if `rezify_runtime` does not exist. A test checks that every table is granted to `rezify_runtime`, and that `audit_log` is granted only `SELECT` and `INSERT`.

## Connections

Each Rezify process opens up to 32 connections (`DefaultMaxConns`), unless `REZIFY_DATABASE_URL` sets `pool_max_conns`. Keep the sum over every process under PostgreSQL's `max_connections` (100 by default, a few reserved for superusers): for example 2 API and 2 worker processes and a scheduler need 160, so raise `max_connections` or set `pool_max_conns=16`. With many processes, put PgBouncer in transaction mode in front and size the two together. The load tests ran 5 processes against `max_connections=400`.

## Master key rotation

1. Generate a key: `rezify keys generate`.
2. Put it **first** in `REZIFY_MASTER_KEYS`, keeping the old one: `2:<new>,1:<old>`.
3. Restart **every** instance. An instance still on the old list keeps sealing new secrets under the old key.
4. Run `rezify keys rotate`. Run it again and confirm it reports `re-wrapped 0`.
5. Only then remove the old key.
