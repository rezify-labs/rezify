# Concepts

## Install

One Rezify install serves **one company**. Everything below lives inside it: there is no separate account or organisation to create.

## Apps and environments

An **app** is one product you send for: a shopping app, a rider app, a web store. Each app has two **environments**:

| Environment | Used for | Keys |
|---|---|---|
| **development** | Testing, staging, your own phones | `rzf_test_…` service keys, `pk_test_…` public key |
| **production** | Your real users | `rzf_live_…` service keys, `pk_live_…` public key |

Every subscriber, device, credential, template and notification belongs to exactly one environment. A test key can never reach production data, and the database enforces the separation with row-level security.

## Services and keys

A **service** is one of your backend systems that calls Rezify: the order service, the auth service, a marketing tool. Each service gets **API keys** for the environments it needs, with only the scopes it needs:

| Scope | Allows |
|---|---|
| `notifications:send` | Send notifications and read their status |
| `subscribers:write` | Create subscribers, register devices, set preferences |
| `subscribers:read` | Read subscribers, devices and preferences |
| `templates:write` | Save templates and workflows |
| `workflows:critical` | Save or change critical workflows (they bypass opt-outs) |
| `webhooks:write` | Manage event webhook endpoints |
| `analytics:read` | Read delivery analytics |

A key is shown once when it is created and stored only as a hash. A key can also be limited to one lane.

## Subscribers

A **subscriber** is one of your users, identified by **your own id** (`external_id`), such as `u-123`. Rezify never needs your user's name, email or phone number. A subscriber can carry:

- a **locale** (BCP 47, such as `bn-BD`), to pick the right translation;
- a **timezone** (IANA, such as `Asia/Dhaka`), for quiet hours;
- **attributes**, a small JSON object (up to 50 keys, about 8 KB) that templates can read.

## Devices

A **device** is one push identity: an FCM token, an APNs token, a browser's Web Push subscription, a Huawei token and so on. A device belongs to a subscriber, or is **anonymous** until the user signs in.

- A phone can have several identities, for example an FCM token and a Xiaomi token. Register them with one `installation_id` and Rezify sends each notification **once per phone**, through the best identity, falling back to the next.
- When a provider says a token is gone, Rezify deactivates the device.
- A subscriber keeps at most 100 active devices (20 through the client API); registering more retires the least recently seen.

## Notifications

A **notification** is one send: who it goes to (the **audience**) and what it says (inline **content**, or a **workflow** and its **payload**).

- **Audience:** a list of up to 1,000 subscriber ids, or `all` (every subscriber in the environment).
- **Status:** a list send is `PLANNED` at once. A broadcast goes `ACCEPTED` → `PLANNING` → `PLANNED`.
- **Outcomes:** each device ends as `sent`, `failed`, `invalid` (the token was gone), `skipped` (opted out or at a frequency cap) or `replaced` (delivered through another identity of the same phone). Opens are counted when an SDK reports a tap.

## Lanes

Every notification travels in a **lane**:

| Lane | For | Behaviour |
|---|---|---|
| `LANE_TRANSACTIONAL` | One-time codes, receipts, alerts | Drained first, never held for quiet hours, high priority at the provider |
| `LANE_BULK` (default) | Marketing, digests, broadcasts | Shares capacity fairly, can be held for quiet hours |

A broadcast to `all` must be bulk.

## Templates and workflows

A **template** is a reusable message with `{{tags}}`. A **workflow** points to a template and gives it a **category** (what users opt out of), a lane, an optional frequency cap, and whether it is **critical**. See [Templates and workflows](/docs/templates).

## Members

**Members** are the people who sign in to the dashboard. An install has one or more **owners**; on each app a member is an **admin**, **editor** or **viewer**. See [Dashboard and members](/docs/dashboard).
