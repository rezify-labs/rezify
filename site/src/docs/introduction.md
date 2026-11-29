# Introduction

Rezify is a self-hosted notification platform. It sends push notifications to Android phones, iPhones and web browsers for every app and backend service your company runs, and you manage it all from one web dashboard. It runs on your own servers, so your users' data and devices never leave your infrastructure.

## What you get

- **One API for every push service.** Firebase Cloud Messaging, Apple Push Notification service, Web Push, Huawei Push Kit, Xiaomi MiPush, OPPO Push, vivo Push, Honor Push and UnifiedPush.
- **Many apps in one install.** Each app has a **development** and a **production** environment. Backend services call the API with scoped keys.
- **Templates and workflows.** Versioned message templates with `{{tags}}` and translations, sent by workflow key with a payload.
- **User control.** Preferences per category, quiet hours in each user's timezone, and frequency caps.
- **Delivery you can see.** Sent, failed, skipped and opened for every notification, plus signed webhooks to your backend.
- **SDKs.** Android and Web SDKs register devices, tie them to your signed-in users and report opens. iOS is next.
- **A dashboard for the team.** Roles per app, two-person approval for production sends, and TOTP sign-in.

## How the pieces fit

| Piece | What it does |
|---|---|
| **Your backend** | Creates subscribers (your users), and sends notifications with a service key |
| **Your apps** | Register their push tokens through the client API, with the environment's public key |
| **Rezify API** | Accepts sends over REST, gRPC, gRPC-Web and Connect, on one port |
| **Planner and workers** | Split large audiences into batches, render messages, and deliver through each push service |
| **Scheduler** | Releases held sends, retries stalled work, and cleans up old data |
| **PostgreSQL and Redis** | Store everything durable; Redis carries the queues and the counters |

## Where to go next

- [Quick start](/docs/quick-start): install Rezify and send your first push.
- [Concepts](/docs/concepts): apps, environments, keys, subscribers and devices.
- [Sending](/docs/sending): the send API, audiences, lanes and idempotency.
- [Providers](/docs/providers): set up Firebase, Apple, Huawei and the rest.
