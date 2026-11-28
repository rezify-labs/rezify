# API reference

One protobuf contract is served four ways on the same port: **REST** (`/v1/…`), **gRPC**, **gRPC-Web** and **Connect** (`/rezify.v1.<Service>/<Method>`). OpenAPI files for the REST form ship with each release.

## Authentication

| Caller | Header |
|---|---|
| Backend services | `Authorization: Bearer rzf_live_…` or `rzf_test_…` |
| Apps (client API) | `X-Rezify-App-Key: pk_…`, plus `X-Rezify-Subscriber-Id` and `X-Rezify-Subscriber-Hash` for a signed-in user |
| Dashboard | The session cookie and `X-Rezify-CSRF` |

`rzf_live_` keys work only on production environments, `rzf_test_` keys only on development.

## Server API

| Method | REST | Scope |
|---|---|---|
| Upsert a subscriber | `PUT /v1/environments/{env}/subscribers/{external_id}` | `subscribers:write` |
| Get a subscriber | `GET /v1/environments/{env}/subscribers/{external_id}` | `subscribers:read` |
| List subscribers | `GET /v1/environments/{env}/subscribers?prefix=` | `subscribers:read` |
| List a subscriber's devices | `GET …/subscribers/{external_id}/devices` | `subscribers:read` |
| Register a device | `POST /v1/environments/{env}/devices` | `subscribers:write` |
| Deactivate a device | `POST /v1/environments/{env}/devices:deactivate` | `subscribers:write` |
| Set preferences and quiet hours | `PUT …/subscribers/{external_id}/preferences` | `subscribers:write` |
| Get preferences | `GET …/subscribers/{external_id}/preferences` | `subscribers:read` |
| Send a notification | `POST /v1/environments/{env}/notifications` | `notifications:send` |
| Get a notification | `GET /v1/environments/{env}/notifications/{id}` | `notifications:send` |
| List notifications | `GET /v1/environments/{env}/notifications` | `notifications:send` |
| Estimate an audience | `POST /v1/environments/{env}/notifications:estimate` | `notifications:send` |
| Save a template | `PUT /v1/environments/{env}/templates/{key}` | `templates:write` |
| Get a template | `GET /v1/environments/{env}/templates/{key}?version=` | `templates:write` |
| Save a workflow | `PUT /v1/environments/{env}/workflows/{key}` | `templates:write` |
| Webhook endpoints | `POST/GET /v1/environments/{env}/webhooks`, `GET/PUT/DELETE …/webhooks/{id}` | `webhooks:write` |
| Rotate a webhook secret | `POST …/webhooks/{id}/rotate-secret` | `webhooks:write` |
| Webhook log and replay | `GET …/webhooks/{id}/deliveries`, `POST …/webhooks/{id}/replay` | `webhooks:write` |

## Client API

| Method | REST |
|---|---|
| Register a device | `POST /v1/client/devices` |
| Deactivate a device | `POST /v1/client/devices:deactivate` |
| Report an open | `POST /v1/client/opens` |
| Get or set preferences | `GET/PUT /v1/client/preferences` |

## Register a device

```json
{
  "subscriberExternalId": "u-123",
  "platform": "PLATFORM_ANDROID",
  "provider": "PROVIDER_FCM",
  "token": "<push token>",
  "appVersion": "2.4.0",
  "installationId": "<stable id for this app installation>"
}
```

| Provider | Platform |
|---|---|
| `PROVIDER_APNS` | `PLATFORM_IOS` |
| `PROVIDER_WEBPUSH` | `PLATFORM_WEB` (the token is the subscription JSON) |
| `PROVIDER_HMS`, `_XIAOMI`, `_OPPO`, `_VIVO`, `_HONOR`, `_UNIFIEDPUSH` | `PLATFORM_ANDROID` |
| `PROVIDER_FCM` | any |

## Limits

- Request bodies up to 1 MiB, 15 seconds per call; NUL bytes are refused.
- Subscriber attributes: 50 keys and about 8 KB.
- Audiences: up to 1,000 external ids, or `all`.

## Errors

The `google.rpc.Status` shape, `{"code", "message", "details"}`:

| HTTP | Code | Meaning |
|---|---|---|
| 400 | `InvalidArgument` | The request is invalid; the message says which field |
| 401 | `Unauthenticated` | A missing, wrong, expired or revoked key |
| 403 | `PermissionDenied` | A missing scope, the wrong lane, or the wrong environment kind |
| 404 | `NotFound` | Nothing there (the id is never echoed) |
| 429 | `ResourceExhausted` | Rate limited (see `Retry-After`), or the body is too large |
