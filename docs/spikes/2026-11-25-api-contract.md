# Spike 1.1: one protobuf contract for REST and gRPC

Date: 2026-11-25 · Result: **adopt** · Throwaway code was kept out of the repo.

## Question

Can one protobuf contract serve gRPC, gRPC-Web, Connect and REST from the same handlers, behind one auth interceptor, with a usable generated OpenAPI document?

## Versions tried (all released more than 14 days before the spike)

| Tool | Version | Notes |
|---|---|---|
| buf | v1.75.0 | Lint `STANDARD`, deps from BSR (`googleapis`) |
| connect-go | **v2.0.2** (`connectrpc.com/connect/v2`) | New major: services register on `*connect.Server`, transports live in `connecthttp` |
| vanguard-go | v0.5.0 | Built on connect v2; pre-1.0, so pin exactly |
| protoc-gen-connect-openapi | v0.30.0 | Now under the ConnectRPC org (`connectrpc.com/protoc-gen-connect-openapi`) |
| protobuf-go | v1.36.12 | |

## What was proven (tests passed under `-race`)

1. A typed gRPC client over HTTP/2 without TLS, a Connect client and plain REST (`POST /v1/notifications`, `GET /v1/notifications/{id}`) all reach the same handler.
2. One `connect.ServerInterceptor` guards every protocol. Calls without a valid key got gRPC `Unauthenticated` and REST `401`, and the handler ran **0** times.
3. `google.api.http` with `response_body` unwraps buf-style `GetXResponse` wrappers, so REST returns the plain resource.
4. Handler errors map to HTTP status: `InvalidArgument` became `400`.
5. The generated OpenAPI passes Redocly once a `base=` file supplies `info.license` and `servers`.

## Consequences for Phase 1

- **API source of truth is protobuf** (`proto/rezify/v1`), generated with `buf generate`. Generated Go code and OpenAPI are committed; CI regenerates them and fails on any diff.
- Use connect-go **v2** directly; v1 would be legacy from day one.
- **REST errors use the `google.rpc.Status` shape** that Vanguard emits (`{"code": <grpc code>, "message", "details"}`). Rezify puts its stable error reason and the request id in an `ErrorInfo` detail. This replaces the hand-written `Error` schema idea.
- Generated OpenAPI is **3.1.0**. The Phase 0 hand-written spec (health probes only) and its kin-openapi drift test stay for the plain-HTTP probes; RPC routes cannot drift because Vanguard builds them from the same descriptors.
- Vanguard installs a catch-all `/` handler, so it is mounted on its own sub-mux for `/v1/` to keep `/healthz` and `/readyz` separate.
- Vanguard is pre-1.0: pin it, and keep a REST mapping test for every annotated method so an upgrade that changes behaviour fails CI.
