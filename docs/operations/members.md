# Dashboard members

Members are the people who sign in to the dashboard. One install is one company: members are install-wide, and each holds a role per app.

| Role | Where | May |
|---|---|---|
| owner | the whole install | everything: add and disable members, set roles on any app, require TOTP |
| admin | one app | give and take roles on that app |
| editor | one app | (Phase 2: templates, workflows, sends from the dashboard) |
| viewer | one app | (Phase 2: read-only) |

## The first owner

There is no dashboard to sign up from, so the first owner comes from the CLI. The password is read from stdin, so it stays out of shell history and the process list:

```sh
rezify admin create-owner you@example.com
# type the password (12 to 1,024 bytes) and press Enter
```

Use a password manager's generated password.

## Signing in

`POST /v1/dashboard/login` with `{"email", "password", "totpCode"}` sets the `__Host-rezify_session` cookie and returns `csrfToken`. Send the cookie and `X-Rezify-CSRF: <csrfToken>` on every other call.

- The cookie is `Secure`: browsers send it over HTTPS only, or to `localhost`. Serve the dashboard over TLS (`docs/operations/tls.md`).
- A session ends after 30 minutes idle or 12 hours, whichever comes first.
- Every failure answers "wrong email, password or code", whether or not the email is a member.

## TOTP

A member enrols with `EnrollTotp` (it returns an `otpauth://` URI to open in an authenticator app or show as a QR code) and confirms with a first code (`ConfirmTotp`). From then on, sign-in needs a code, and each code works once.

- TOTP secrets are sealed with the master keys: enrolment needs `REZIFY_MASTER_KEYS`, and `rezify keys rotate` re-wraps them.
- An owner can require TOTP for everyone (`SetRequireTotp`). Members without it can then only enrol, read their profile and sign out.
- In the dashboard: the member card in the sidebar opens **Account**, which shows the QR code and the key, and asks for the first code. While the install requires TOTP and a member has none, that page is all the dashboard shows them.
- Enrolment trusts the first session to enrol: while a member has no TOTP, anyone holding their password can enrol their own authenticator. Turn the requirement on soon after creating members, and use `reset-totp` if a member finds a factor they did not enrol.

## Recovery

| Problem | Command | Effect |
|---|---|---|
| Forgotten password | `rezify admin reset-password EMAIL` (new password on stdin) | Sets it and ends the member's sessions |
| Lost authenticator | `rezify admin reset-totp EMAIL` | Removes TOTP and ends the member's sessions; the member enrols again |
| Locked out by failed sign-ins | wait, or `reset-password` | See below |

Every command is audited.

## Brute-force limits

Every sign-in attempt and TOTP confirmation takes a token per address (`REZIFY_RATE_LIMIT_DASHBOARD_LOGIN_FAILURES`, default `0.1,10`: 10, then 6 a minute) per account and address (`REZIFY_RATE_LIMIT_DASHBOARD_MEMBER_FAILURES`, default `0.02,5`: 5, then about 1 a minute) and per account from every address (`REZIFY_RATE_LIMIT_DASHBOARD_ACCOUNT_FAILURES`, default `0.2,50`: 50, then 12 a minute), all before the password is hashed. An IPv6 address counts by its /48 here. Successful sign-ins count too: counting only failures, after the fact, let a burst of concurrent guesses all pass. So guesses from one address cannot keep the member from signing in elsewhere; only attempts from about a dozen addresses at once can, and the account-wide limit bounds how fast any password can be guessed.

The account limit means anyone who knows a member's email can slow that member's sign-ins by failing them on purpose. It does not let them in. If that happens, raise the account limit for a while, or block the addresses at your proxy.

Each sign-in hashes the password with Argon2id (64 MiB). Each Rezify process runs at most 4 hashes at a time; more sign-ins wait.

## Members screen

**Members** in the dashboard is for the current app's admins and owners:

- **This app:** everyone with a role on the app, their role (change it in place) and remove. Nobody changes or removes their own role there.
- Owners also **add** an existing member to the app, and on **Everyone** create members, disable them, and require TOTP for the whole install.
- Admins cannot add members: they only see the app's own members, so the screen does not reveal who else has an account. An owner adds them.

## Test sends

Each environment gets 10 test sends, then 12 a minute (`REZIFY_RATE_LIMIT_DASHBOARD_TEST_SENDS`, default `0.2,10`), shared by every member: each one calls the provider.

## Disabling a member

`DisableMember` stops the member signing in and ends their sessions. The last active owner cannot be disabled.
