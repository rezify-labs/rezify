<p align="center"><img src="brand/rezify-avatar-1024.png" width="120" alt="Rezify logo"></p>

<h1 align="center">Rezify</h1>
<p align="center">Open source notification infrastructure. Push, in-app, email, SMS and chat from one self-hosted service.</p>

> **Status: pre-alpha.** Phase 0 (foundation) is in progress. Nothing here is ready for production yet.

## What Rezify will do

- Send push notifications through FCM, APNs, Web Push, Huawei and other OEM channels from one API.
- Serve many apps and many backend services from one install, each app with development and production environments.
- Let teams configure everything from a web dashboard: credentials, templates, segments, workflows.
- Scale out by role (`api`, `planner`, `worker`, `scheduler`, `realtime`) on PostgreSQL and Redis.

Read the [core design](docs/specs/2026-11-25-rezify-core-design.md) for the full picture.

## Build from source

Requires Go 1.26 or newer.

```bash
git clone https://github.com/rezify-labs/rezify.git
cd rezify
make build
REZIFY_QUEUE_DRIVER=memory ./bin/rezify serve --roles api
curl localhost:8080/healthz
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report security issues privately, as described in [SECURITY.md](SECURITY.md).

## License

The Rezify server is licensed under [AGPL-3.0](LICENSE). Client and server SDKs are licensed under Apache-2.0.
