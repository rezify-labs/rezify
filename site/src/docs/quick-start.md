# Quick start

This guide runs Rezify on one Linux server with Docker, creates your first app and sends a push. It takes about 20 minutes.

> You need the Rezify binary or container image that comes with your license, Docker, and a domain name pointing at the server (Rezify serves its dashboard and API over HTTPS only).

## 1. Start PostgreSQL and Redis

Rezify needs PostgreSQL 17 or newer and Redis.

```bash
docker network create rezify
docker run -d --name rezify-pg --network rezify -e POSTGRES_PASSWORD='choose-a-strong-password' \
  -v rezify-pg:/var/lib/postgresql/data postgres:17-alpine
docker run -d --name rezify-redis --network rezify redis:7-alpine
```

## 2. Create the database roles

Rezify uses two roles: an **owner** that runs migrations, and a **runtime** role that owns nothing. Rezify refuses to start as a superuser or as the table owner.

```bash
docker exec -i rezify-pg psql -U postgres <<'SQL'
CREATE ROLE rezify_owner   LOGIN PASSWORD 'owner-password'   NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify_runtime NOLOGIN                           NOSUPERUSER NOBYPASSRLS;
CREATE ROLE rezify         LOGIN PASSWORD 'runtime-password' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime;
CREATE DATABASE rezify OWNER rezify_owner;
SQL
```

## 3. Configure Rezify

Generate a master key. It encrypts provider credentials and other secrets at rest; keep it in your secret store.

```bash
docker run --rm "$REZIFY_IMAGE" keys generate > master.key
```

Put the settings in an environment file, readable only by you:

```bash
cat > rezify.env <<'EOF'
REZIFY_DATABASE_URL=postgres://rezify:runtime-password@rezify-pg/rezify?sslmode=disable
REZIFY_MIGRATION_DATABASE_URL=postgres://rezify_owner:owner-password@rezify-pg/rezify?sslmode=disable
REZIFY_REDIS_URL=redis://rezify-redis:6379
REZIFY_MASTER_KEYS=1:<the last line of master.key>
REZIFY_TLS_MODE=acme
REZIFY_TLS_DOMAINS=push.example.com
REZIFY_TLS_ACME_ACCEPT_TOS=true
EOF
chmod 600 rezify.env
```

With `acme`, Rezify gets and renews its own certificate on port 443. If a proxy or load balancer terminates TLS instead, see [Operations](/docs/operations#tls).

## 4. Migrate and start

```bash
docker run --rm --network rezify --env-file rezify.env "$REZIFY_IMAGE" migrate
docker run -d --name rezify --network rezify --env-file rezify.env -p 443:8080 "$REZIFY_IMAGE" serve --roles all
```

`--roles all` runs the API, planner, worker and scheduler in one process. Split them across machines when you need more capacity.

## 5. Create the first owner and an app

```bash
docker exec -it rezify rezify admin create-owner you@example.com   # type a password, press Enter
docker exec rezify rezify admin create-app "Shop"
```

`create-app` prints the app's **development** and **production** environments, each with a public key (`pk_test_…`, `pk_live_…`). Sign in to the dashboard at `https://push.example.com/` with the owner's email and password.

## 6. Connect a push service

In the dashboard, open **Setup** and upload your Firebase **service account key** for the development environment (Firebase console → Project settings → Service accounts → Generate new private key). See [Providers](/docs/providers) for Apple, Web Push and the others.

## 7. Create an API key

Open **API keys**, create a key for your backend with the `notifications:send` and `subscribers:write` scopes, and copy it. It is shown once.

## 8. Register a device and send

Your app registers its push token with the [Android SDK](/docs/android-sdk) or [Web SDK](/docs/web-sdk). For a first test, register a token from your backend:

```bash
export REZIFY=https://push.example.com ENV=<development environment id> KEY=rzf_test_...

curl -X PUT "$REZIFY/v1/environments/$ENV/subscribers/u-123" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{"locale":"en"}'

curl -X POST "$REZIFY/v1/environments/$ENV/devices" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "subscriberExternalId": "u-123", "platform": "PLATFORM_ANDROID",
  "provider": "PROVIDER_FCM", "token": "<the phone FCM token>"
}'

curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \
  -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -d '{
  "audience": {"subscribers": {"externalIds": ["u-123"]}},
  "content": {"title": "Hello from Rezify", "body": "Your first push"}
}'
```

The notification appears on the phone, and on the dashboard's **Notifications** page with its delivery counts.
