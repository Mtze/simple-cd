---
title: "Plan: fresh roles through refresh tokens"
nav_exclude: true
---

# Plan: fresh roles through refresh tokens

Implements [ADR 0014](../adr/0014-role-refresh-with-refresh-token-cookie.md).
Status: built on branch `role-refresh` (2026-12-02).
Comes before the [access view](target-access.md), which shows the refresh interval.

## Decisions

From the grilling of the access view:

1. Role changes must reach a logged-in user without logging out. A "reload roles" link (silent new login) and a shorter session were rejected in favour of refresh tokens.
2. The refresh token lives in an HttpOnly cookie, not in the database. The browser cannot refresh by itself, because the client is confidential.
3. Keycloak rejects the refresh: the session ends. This ties the simple-cd session to Keycloak's SSO Session Idle, on purpose.
4. Keycloak unreachable: keep the roles, retry after the next interval. Never worse than today, because the session TTL still applies.
5. `SIMPLECD_ROLE_REFRESH`, default `5m`, `0` turns it off.
6. The new ID token is verified like at login, `sub` must match, no client role ends the session, role changes write `auth.roles`, name and email update too.
7. Its own pull request, after the MCP change is committed, because both touch `internal/auth/auth.go` and the Keycloak and environment docs.

Settled while writing the plan:

- A missing refresh cookie on a due session ends the session. Otherwise a disabled user could keep a stolen or old session cookie alive by dropping the refresh cookie. Sessions from before the upgrade therefore end once; with a live SSO session the new login is silent.
- The refresh call gets a timeout of 5 seconds, so a hanging Keycloak delays one request at most that long.
- The long-lived `/api/events` stream refreshes only when it connects; the UI reconnects on its own.

## Steps

### 1. Store

- Migration `004_session_roles_checked.sql`: `ALTER TABLE sessions ADD COLUMN roles_checked_at TIMESTAMPTZ NOT NULL DEFAULT now();` (take the next free number if the MCP change adds a migration first).
- `Session.RolesCheckedAt`.
- `ClaimRoleRefresh(ctx, idHash, seen time.Time) (bool, error)`: `UPDATE sessions SET roles_checked_at = now() WHERE id_hash = $1 AND roles_checked_at = $2`, true when one row changed.
- `UpdateSessionUser(ctx, idHash, name, email string, roles []string) error`.
- Tests with the dev Postgres: only one of two claims with the same `seen` wins.

### 2. Auth

- `Config.RoleRefresh time.Duration`; `0` turns it off.
- `Callback`: when refresh is on and the token response has a refresh token, set the refresh cookie with the session lifetime.
- `Middleware`: after loading the session, when refresh is on and `roles_checked_at` is older than the interval and `ClaimRoleRefresh` wins, call `refresh`:
  - no refresh cookie: delete session, `401`.
  - `a.oauth.TokenSource(ctx, &oauth2.Token{RefreshToken: rt}).Token()` with a 5 second timeout.
  - `*oauth2.RetrieveError` with `invalid_grant`: delete session, clear both cookies, `401`.
  - other errors: log a warning, keep the roles.
  - verify `id_token` with `a.verifier`, check `sub` against `Session.Subject`, map claims with `Claims.User`.
  - no client role: delete session, `401`, log it like the refused login.
  - roles changed: audit `auth.roles` with `old` and `new`.
  - `UpdateSessionUser`, set the new refresh cookie when Keycloak sent one.
- `Logout`: clear the refresh cookie as well.
- Tests in `auth_test.go` against `fakeKeycloak`, which gets a `refresh_token` grant: refresh picks up a new role; `invalid_grant` ends the session; missing cookie ends the session; Keycloak down keeps the roles; `sub` mismatch ends the session; no refresh before the interval; `0` sets no cookie.

### 3. Settings and chart

- `cmd/simple-cd`: `SIMPLECD_ROLE_REFRESH` with `config.ParseDuration`, default `5m`.
- `/api/me` adds `roleRefreshSeconds` (0 when off) for the access view's hint.
- Helm: `oidc.roleRefresh` (default `5m`) in `values.yaml` and the deployment template next to `oidc.sessionTTL`, and in `docs/admin/installation.md`.

### 4. Docs and changelog

- `docs/reference/environment.md`: `SIMPLECD_ROLE_REFRESH`.
- `docs/reference/api.md` and `web/src/api/types.ts`: `roleRefreshSeconds` in `/api/me`.
- `docs/admin/keycloak.md`: role changes apply within the interval; SSO Session Idle now ends simple-cd sessions; the client must issue refresh tokens (Keycloak's default); "delete the user's sessions in Postgres" stays as the way to cut access at once.
- `docs/admin/security.md` and the `security-invariants` skill: the refresh token lives only in the cookie; a due session without it ends.
- `docs/users/troubleshooting.md`: "log out and in again after a role change" becomes "wait up to 5 minutes".
- `docs/architecture/flows.md`: the refresh in the login flow.
- `CHANGELOG.md`, Unreleased: Added (role refresh) and Changed (sessions end with the Keycloak SSO session).

### 5. Verify

- `verify-change` with the dev Postgres.
- e2e: log in as alice, grant her a role through the Keycloak admin API in the test, wait for the interval (set to a few seconds in `e2e/values.yaml`), check that `/api/me` shows it; then remove all roles and check `401`.
- `security-invariants` review.
