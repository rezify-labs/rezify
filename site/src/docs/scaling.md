# Scaling

Rezify starts as one process on one machine and grows by running more processes of the parts that are busy. Nothing in its design needs sticky sessions or a single coordinator: every part can run on several machines.

## The parts

`rezify serve --roles …` picks what a process does. `all` runs every role.

| Role | What it does | How many |
|---|---|---|
| `api` | Serves REST, gRPC, gRPC-Web, Connect and the dashboard | Any number, behind a load balancer. Stateless |
| `planner` | Splits a send into batches of 1,000 subscribers | Any number. Each notification is claimed by one planner at a time |
| `worker` | Loads each batch's devices and sends them through the push services | Any number. Add these first for throughput |
| `scheduler` | Maintenance: partitions, retention, quiet-hours releases, stalled-plan recovery | Any number. One leads; another takes over within about 20 s |

## Stage 1: one machine

```bash
REZIFY_QUEUE_DRIVER=redis REZIFY_REDIS_URL=redis://:pass@redis:6379/0 \
rezify serve --roles all
```

One process with PostgreSQL and Redis next to it. In our load tests a single process on one machine delivered a broadcast to **50,000 phones at about 16,000 phones per second** against test push services, and 20,000 phones at about 5,000 per second. That is enough for most companies.

The memory queue (`REZIFY_QUEUE_DRIVER=memory`) is for development only: it keeps jobs inside one process and refuses to start unless that process runs every role.

## Stage 2: split the roles

When one machine is busy, run the roles as separate processes, on one or several machines. They share PostgreSQL and Redis:

```bash
# Machine A and B, behind a load balancer
rezify serve --roles api

# Machine C, D, ... (as many as throughput needs)
rezify serve --roles planner,worker

# Any machine, one or two copies
rezify serve --roles scheduler
```

- Every process needs the same `REZIFY_DATABASE_URL`, `REZIFY_REDIS_URL` and `REZIFY_MASTER_KEYS`. Workers use the master keys to open provider credentials.
- Put a TLS load balancer in front of the `api` processes and declare it with `REZIFY_TLS_BEHIND_PROXY=true` and `REZIFY_TRUSTED_PROXIES`, so rate limits see the real client address.
- Every role answers `/healthz` and `/readyz`, so any orchestrator (systemd, Docker, Kubernetes) can restart it.

## What to add when

| You see | Add |
|---|---|
| Broadcasts take long; push queues grow | More `worker` processes |
| Big broadcasts wait to start | More `planner` processes |
| API latency or 429s from your own traffic | More `api` processes |
| Database connections run out | PgBouncer, or a smaller pool |
| Sends stop at a fixed rate whatever you add | The push service's quota: ask the provider to raise it |

## PostgreSQL

- Each process opens up to **32 connections**. Change it with `pool_max_conns` in `REZIFY_DATABASE_URL`, for example `…/rezify?pool_max_conns=16`.
- Keep `processes × pool` under PostgreSQL's `max_connections` (100 by default, a few reserved for superusers). Two `api`, two `worker` processes and a scheduler need about 160: raise `max_connections`, lower the pool, or put **PgBouncer in transaction mode** in front. Our load tests ran five processes against `max_connections=400`.
- The high-volume tables are partitioned by time and old partitions are dropped whole, so storage stays flat: deliveries are kept 30 days, notifications 13 months, opens 90 days. Each notification's outcome counts are kept as long as the notification.
- Writes per send grow with batches, not devices: delivery outcomes are written in one statement per 500 devices.

## Redis

- Redis holds the queues, per-device deduplication, frequency-cap counters and rate limits. A single primary with persistence (`appendonly yes`) is enough; give it a password and keep it on a private network.
- Queue memory stays bounded: planners pause while the batch queue holds 10,000 jobs or the push queues 20,000, and resume on their own.

## Inside a worker

- Each process runs up to **64 jobs per push service at once**, and at most **256 sends in flight** per push service. A slow or failing service never blocks the others.
- Jobs carry device ids only, never tokens or message text. A device is sent once per notification even when a job is retried; retryable failures are tried again, up to five sends.
- Transactional sends (one-time codes, alerts) have their own lane, so a large campaign never delays them.

## Checklist for a bigger install

1. Use the Redis queue and split `api` from `planner,worker`.
2. Run at least two of each role on different machines, and two schedulers.
3. Size PostgreSQL connections, or add PgBouncer in transaction mode.
4. Back up PostgreSQL and the master keys, and keep Redis persistent (`appendonly yes`).
5. Watch `sent`, `failed` and `skipped` per notification and your push services' quota pages.

Need help sizing an install? See [For business](/#business).
