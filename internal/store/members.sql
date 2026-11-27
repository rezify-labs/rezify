-- Dashboard members, roles and sessions (migration 00016). Install-wide tables, reached
-- through Store.Admin.

-- name: CreateMember :one
INSERT INTO members (id, email, password_hash, owner) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetMemberByEmail :one
SELECT * FROM members WHERE email = $1;

-- name: GetMember :one
SELECT * FROM members WHERE id = $1;

-- name: ListMembers :many
-- Keyset pages in id order, without secrets.
SELECT id, email, owner, status, (totp_enabled_at IS NOT NULL)::boolean AS totp_enabled, created_at, last_login_at
FROM members WHERE id > @after_id::uuid ORDER BY id LIMIT @page_size::integer;

-- name: SetMemberStatus :execrows
UPDATE members SET status = $2 WHERE id = $1;

-- name: LockActiveOwners :many
-- Locks every active owner, so two owners disabling each other cannot leave none.
SELECT id FROM members WHERE owner AND status = 'active' ORDER BY id FOR UPDATE;

-- name: TouchMemberLogin :exec
UPDATE members SET last_login_at = now() WHERE id = $1;

-- name: SetPendingTOTP :execrows
-- A new secret waits for its first code. An enabled one is never replaced here.
UPDATE members SET totp_sealed = $2, totp_key_version = $3, totp_last_step = 0
WHERE id = $1 AND totp_enabled_at IS NULL;

-- name: EnableTOTP :execrows
-- Only the secret the member was shown: a second enrolment meanwhile wins.
UPDATE members SET totp_enabled_at = now(), totp_last_step = @step::bigint
WHERE id = @id::uuid AND totp_sealed = @sealed::bytea AND totp_enabled_at IS NULL;

-- name: UseTOTPStep :execrows
-- Atomic, so two logins racing with one code cannot both pass.
UPDATE members SET totp_last_step = @step::bigint WHERE id = @id::uuid AND totp_last_step < @step::bigint;

-- name: ListMembersNeedingTOTPRewrap :many
SELECT id, totp_sealed FROM members
WHERE totp_sealed IS NOT NULL AND totp_key_version <> @current_version::integer AND id > @after_id::uuid
ORDER BY id LIMIT 500;

-- name: RewrapMemberTOTP :execrows
UPDATE members SET totp_sealed = $2, totp_key_version = $3 WHERE id = $1 AND totp_sealed = @old_sealed::bytea;

-- name: SetMemberRole :exec
INSERT INTO member_roles (member_id, app_id, role) VALUES ($1, $2, $3)
ON CONFLICT (member_id, app_id) DO UPDATE SET role = EXCLUDED.role;

-- name: DeleteMemberRole :execrows
DELETE FROM member_roles WHERE member_id = $1 AND app_id = $2;

-- name: ListMemberRoles :many
-- A member holds at most one role per app; apps are few.
SELECT app_id, role FROM member_roles WHERE member_id = $1 ORDER BY app_id LIMIT 1000;

-- name: ListAppMembers :many
-- Members holding a role on one app, keyset by member id (index member_roles_by_app).
SELECT m.id, m.email, m.owner, m.status, (m.totp_enabled_at IS NOT NULL)::boolean AS totp_enabled, m.last_login_at, r.role
FROM member_roles r JOIN members m ON m.id = r.member_id
WHERE r.app_id = @app_id::uuid AND r.member_id > @after_id::uuid
ORDER BY r.member_id LIMIT @page_size::integer;

-- name: AppExists :one
SELECT EXISTS (SELECT 1 FROM apps WHERE id = $1);

-- name: CreateSession :exec
INSERT INTO member_sessions (id, member_id, token_hash, csrf_hash, ip, user_agent, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetSession :one
-- A live session of an active member; idle sessions are refused by the caller.
SELECT s.id, s.member_id, s.csrf_hash, s.last_seen_at, s.expires_at, m.email, m.owner,
       (m.totp_enabled_at IS NOT NULL)::boolean AS totp_enabled,
       (SELECT i.require_totp FROM install_settings i WHERE i.id)::boolean AS require_totp
FROM member_sessions s JOIN members m ON m.id = s.member_id
WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now() AND m.status = 'active';

-- name: TouchSession :exec
-- At most one write per session per minute.
UPDATE member_sessions SET last_seen_at = now()
WHERE id = $1 AND revoked_at IS NULL AND last_seen_at < now() - interval '1 minute';

-- name: RevokeSession :execrows
UPDATE member_sessions SET revoked_at = now() WHERE id = $1 AND member_id = $2 AND revoked_at IS NULL;

-- name: RevokeMemberSessions :execrows
UPDATE member_sessions SET revoked_at = now() WHERE member_id = $1 AND revoked_at IS NULL;

-- name: ListSessions :many
SELECT id, ip, user_agent, created_at, last_seen_at, expires_at FROM member_sessions
WHERE member_id = $1 AND revoked_at IS NULL AND expires_at > now()
ORDER BY created_at DESC LIMIT 100;

-- name: DeleteOldSessions :execrows
-- Expired a day ago or more; bounded per call.
DELETE FROM member_sessions WHERE id IN (
    SELECT id FROM member_sessions WHERE expires_at < now() - interval '1 day' ORDER BY expires_at LIMIT 1000);

-- name: GetInstallSettings :one
SELECT require_totp FROM install_settings WHERE id;

-- name: SetRequireTOTP :exec
UPDATE install_settings SET require_totp = $1 WHERE id;

-- name: SetMemberPassword :execrows
UPDATE members SET password_hash = $2 WHERE id = $1;

-- name: ResetMemberTOTP :execrows
-- Recovery from the CLI for a member who lost their authenticator.
UPDATE members SET totp_sealed = NULL, totp_key_version = NULL, totp_enabled_at = NULL, totp_last_step = 0 WHERE id = $1;

-- name: MemberRoleForEnvironment :one
-- A member's role on the app an environment belongs to; no row when they hold none.
SELECT r.role FROM member_roles r JOIN environments e ON e.app_id = r.app_id
WHERE r.member_id = @member_id::uuid AND e.id = @env_id::uuid;

-- name: ListAppsWithEnvironments :many
-- Every app and its environments, for the dashboard's switcher; apps are few.
SELECT a.id AS app_id, a.name AS app_name, e.id AS env_id, e.kind, e.public_key
FROM apps a JOIN environments e ON e.app_id = a.id
ORDER BY a.name, a.id, e.kind
LIMIT 2000;
