---
title: "0014 Fresh roles through a refresh token in a cookie"
parent: Architecture decisions
nav_order: 14
---

# 0014 Fresh roles through a refresh token in a cookie

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

simple-cd reads the roles from the ID token at login and keeps them in the session for `SIMPLECD_SESSION_TTL`, 4 hours by default ([ADR 0006](0006-keycloak-sessions-and-client-roles.md)).
A role an admin grants in Keycloak shows up only after the next login, and a user disabled in Keycloak keeps access until the session ends.
The access view of [ADR 0013](0013-permissions-as-role-groups.md) makes the first problem visible: it shows a missing role the user already has in Keycloak.

simple-cd is a confidential client, so only the server can use a refresh token.
The `sessions` table stores the SHA-256 of the session cookie, so a database leak yields no usable session.

## Decision

- At login the server keeps the refresh token from Keycloak in a second cookie, `simplecd_refresh` (`__Host-` on https, HttpOnly, Secure, SameSite=Lax), never in the database.
- When the roles of a session are older than `SIMPLECD_ROLE_REFRESH` (default `5m`), the next request refreshes them: a conditional update of `sessions.roles_checked_at` lets exactly one request refresh, which calls Keycloak with the refresh token, verifies the new ID token like at login, checks that `sub` matches the session, and stores roles, name and email. It sets the new refresh token cookie.
- Keycloak rejects the refresh (`invalid_grant`), the refresh cookie is missing, or the new token has no client role: the server deletes the session and answers `401`, so the UI starts a new login.
- Keycloak is unreachable or answers with an error other than `invalid_grant`: the session keeps its roles and retries after the next interval.
- A change of roles writes the audit event `auth.roles` with the old and new roles.
- `SIMPLECD_ROLE_REFRESH=0` turns this off: no refresh cookie, roles change at login only, as before.

## Consequences

- Granted roles arrive within 5 minutes, and a user disabled in Keycloak loses access within 5 minutes instead of up to 4 hours.
- The server stores no refresh token; using one needs the browser cookie and the client secret.
- The simple-cd session now ends when the Keycloak SSO session ends, so Keycloak's **SSO Session Idle** (30 minutes by default) applies: after a longer break users see the Keycloak login form.
- Every active user causes at most one Keycloak request per interval, inside a normal request; a slow Keycloak adds latency to that request, bounded by a short timeout.
- A Keycloak outage does not lock users out; it only delays role changes until `SIMPLECD_SESSION_TTL` ends the session.
- Sessions created before the upgrade have no refresh cookie and end at their first due refresh; with a live SSO session the new login is silent.
