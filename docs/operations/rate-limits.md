# Rate limits and client addresses

Rezify limits API calls in three ways, over REST and gRPC alike:

| Limit | Variable | Default | What it counts |
|---|---|---|---|
| Per address | `REZIFY_RATE_LIMIT_PER_IP` | `2000,4000` | Every API call from one client address, before authentication |
| Failed logins | `REZIFY_RATE_LIMIT_AUTH_FAILURES` | `2,20` | Calls from one address with a missing, wrong or expired key |
| Per key | `REZIFY_RATE_LIMIT_PER_KEY` | `1000,2000` | Every call made with one API key |
| Per device | `REZIFY_RATE_LIMIT_PER_DEVICE` | `0.2,10` | Client SDK calls for one push token (see `identity-verification.md`) |
| In-app inbox | `REZIFY_RATE_LIMIT_INBOX` | `1,30` | Inbox calls of one subscriber |

Client SDK calls (`/v1/client/…`) use their own per-address, failed-login and per-environment limits instead of the first two rows: `REZIFY_RATE_LIMIT_CLIENT_PER_IP`, `_CLIENT_AUTH_FAILURES` and `_CLIENT_PER_ENV`. See `identity-verification.md`.

## Setting a limit

- **Format:** each value is `RATE,BURST`.
  - `RATE` is the sustained number of requests per second. It can be a fraction, such as `0.5`.
  - `BURST` is how many requests can arrive at once after a quiet period.
- **Bounds:** `RATE` must be between 0.001 and 100,000. `BURST` can be at most a day's worth of requests at that rate. Rezify refuses to start otherwise.
- **Precision:** rates are counted to the microsecond, as Redis counts. Above 10,000/s, a limit is exact to within 5%.
- **Switching off:** `off` turns a limit off. Do this only when something in front of Rezify already limits the same thing.
- **Algorithm:** the limits use GCRA. Each key costs one timestamp, and there is no background work.

## When a call is refused

- **Response:** a refused call gets `ResourceExhausted`. Over REST this is HTTP **429**.
- **`Retry-After` header:** the response carries `Retry-After` in whole seconds. A client that waits that long will be let in.
- **Failed logins:**
  - Calls that authenticate are never charged against this limit.
  - Every failure is charged, even when many requests were checked at the same moment. An address can run up a debt of at most ten bursts' worth of time (with the defaults, about 100 s).
  - The key lookup runs on Rezify's clock, not the client's. A client that sends a tiny deadline (`grpc-timeout`, `Connect-Timeout-Ms`) or resets the stream cannot cut the lookup short to avoid being charged.
  - Once an address uses up its allowance, it is refused **before** its key is checked, even when the key is valid. A misconfigured service therefore also blocks well-behaved services that share its address, until its allowance refills.
  - The point is that an address guessing keys cannot make the database do work.
- **IPv6:** clients are limited by their **/64**, the block a single subscriber is normally given.

## Several instances

- **With Redis:** when `REZIFY_REDIS_URL` is set, every instance draws on one budget kept in Redis.
- **Clock:** the Redis server's clock is used, so clock differences between instances do not matter.
- **Timeout:** every Redis call the limiter makes is bounded to 250 ms, including reads from a Redis that accepted the connection and then stopped answering. It is never retried.
- **If Redis fails:** each instance limits on its own memory until Redis recovers, and logs a warning at most every 10 s. Requests are never let through unlimited because Redis is down.
- **Without Redis:** every instance has its own budget. This is exact for a single instance; N instances allow up to N times the limit.

## Client addresses behind a proxy

Rezify sees the proxy's address, not the client's. Tell it which proxies to believe:

```sh
REZIFY_TRUSTED_PROXIES=10.0.0.0/8,192.168.1.5
```

- **How it reads `X-Forwarded-For`:** the header is believed only when the connection comes from one of these addresses. It is read **from the right**: the client is the first entry that is not itself a trusted proxy. A client that sends its own `X-Forwarded-For` is ignored, because the proxy appends the real address after it.
- **Unreadable entries:** an entry that is not an address stops the walk, and the proxy that passed it on is treated as the client.
- **Ranges wider than /8 are refused.** This includes `0.0.0.0/0` and two `/1` halves together, because such ranges would let anyone choose their address.
- **IPv4-mapped forms** such as `::ffff:10.0.0.0/104` are read as the IPv4 range they stand for (`10.0.0.0/8`).
- **Required behind a TLS proxy:** `REZIFY_TLS_BEHIND_PROXY=true` needs `REZIFY_TRUSTED_PROXIES`. Without it every client would share the proxy's limit.
- **TCP load balancers:** if the balancer keeps client addresses (TCP passthrough or the PROXY protocol handled before Rezify), set `REZIFY_TRUSTED_PROXIES=none`.
- **Not supported:** only `X-Forwarded-For` is read. The `Forwarded` header (RFC 7239) and `X-Real-IP` are not.

## Code

- `internal/ratelimit`: the limiters, and the contract they all pass.
- `internal/clientip`: client address resolution.
- `internal/api/api.go`: the `authenticate` interceptor.
- `internal/cli/serve.go`: `rateLimiter`.
