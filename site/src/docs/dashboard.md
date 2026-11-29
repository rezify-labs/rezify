# Dashboard and members

The dashboard is where your team sets up apps, connects push services, writes templates, sends, and watches delivery. It is served by Rezify itself, over HTTPS.

## Screens

| Screen | What it does |
|---|---|
| **Overview** | A readiness checklist, delivery numbers and a chart for 24 hours or 7 days, delivery problems by provider, and monitoring |
| **Setup** | Push service credentials per environment: upload, replace, remove, and a test send |
| **Send** | Send to a list or to everyone, with a message or a workflow, and an estimate of the reach |
| **Notifications** | Every send, newest first, with sent, failed, skipped and opened on each row; production sends waiting for approval |
| **Templates** | Templates with languages, sample values and a live preview; workflows with category, lane, cap and critical |
| **Subscribers** | Search by id, see devices, preferences and quiet hours |
| **Webhooks** | Endpoints, their delivery log, replay and secret rotation |
| **API keys** | Create keys with scopes (shown once), list and revoke |
| **Members** | Roles on the current app; owners manage everyone |

An app and environment switcher sits at the top; production is marked in color so nobody mistakes it for development.

## Roles

| Role | Where | May |
|---|---|---|
| **owner** | The whole install | Everything: create apps and members, set roles anywhere, require TOTP |
| **admin** | One app | Manage roles, credentials, keys and webhooks on that app |
| **editor** | One app | Templates, workflows and sends |
| **viewer** | One app | Read everything, change nothing |

## The first owner

There is no sign-up page. The first owner comes from the command line, with the password read from stdin:

```bash
rezify admin create-owner you@example.com
```

Owners create the other members from the **Members** screen.

## Approvals for production sends

A send to a **production** environment made from the dashboard waits for a second member (editor or above on the app) to approve it. The requester can never approve their own send, owners included. Undecided sends expire after 24 hours. API sends and development sends are not held.

## Signing in and TOTP

- Sign-in asks for a TOTP code only when the account has one. Every failure says "wrong email, password or code", whether or not the email exists.
- Members enrol an authenticator app on their **Account** page (QR code or key), confirmed with a first code. Each code works once.
- An owner can **require TOTP** for everyone; members without it can then only enrol.
- Sessions end after 30 minutes idle or 12 hours. Members can see and end their other sessions.

## Recovery

```bash
rezify admin reset-password member@example.com   # ends their sessions
rezify admin reset-totp member@example.com
```

The last active owner cannot be disabled.
