---
title: "0012 MCP endpoint in the server with Keycloak bearer tokens"
parent: Architecture decisions
nav_order: 12
---

# 0012 MCP endpoint in the server with Keycloak bearer tokens

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

Developers use coding agents such as Claude Code and want them to see what simple-cd sees: projects, targets, artifacts with their readiness, deployments and their logs.
They also want an agent to start a deployment, with a human confirming it.
The Model Context Protocol (MCP) is the common way to give agents tools.

The server only knows the session cookie from the browser login ([ADR 0006](0006-keycloak-sessions-and-client-roles.md)).
An agent cannot run that login, and a copied cookie would carry the CSRF and session risks into a terminal.
The MCP authorization spec expects an OAuth resource server: the client gets an access token from an authorization server and sends it as a bearer token.
Keycloak already is that authorization server for every user.

Repository content reaches the agent through these tools: pull request titles, refs and deployment logs.
That content can carry prompt injection, so an agent must not be able to change more than the user could in the UI, and a human should confirm every change.
MCP clients differ in how they confirm tool calls, and the server cannot see whether a human did.

## Decision

- The server serves MCP itself at `POST /mcp` (Streamable HTTP, JSON responses, no SSE, no sessions), implemented with the standard library in `internal/api`.
  It speaks revisions `2026-07-28` (`server/discover`) and `2025-11-25` (`initialize`), so any MCP client works.
  There is no separate process and no MCP SDK dependency.
- A second, public Keycloak client (`simple-cd-mcp`, PKCE S256, loopback redirect URIs) issues the access tokens.
  MCP clients are pre-registered with this client ID; there is no dynamic client registration.
- The server serves `/.well-known/oauth-protected-resource` (RFC 9728) with the realm as authorization server and answers `401` on `/mcp` with a `WWW-Authenticate: Bearer resource_metadata=...` header.
- `/mcp` accepts only bearer tokens, never the session cookie.
  The server verifies the token with `go-oidc` (signature, issuer, expiry, audience `simple-cd`) and also requires `azp` to be the MCP client and `typ` to be `Bearer`.
  The last two checks matter: the ID token of a browser login also has audience `simple-cd` and must not work as a bearer token.
- Roles come from `resource_access.simple-cd.roles` in the access token, the same client roles as for the UI.
  The same refusals as at login apply: no client role or a reserved username means `401`.
- Read tools call the existing API handlers in process with the user from the token, so role checks, error codes and JSON shapes exist once.
  They cover projects, targets, artifacts, the deploy plan, deployments and a log snapshot.
- State-changing tools are `deploy`, `release_lock` and `set_maintenance`; they call `core` directly and are narrower than the API:
  - `deploy` needs the `digest` from `plan_deployment` plus the artifact's `sha` and `refName`. The server rejects a deploy whose plan changed since (`409 plan_changed`) or whose `sha` or `refName` do not match, so exactly the reviewed state goes out and the confirmation prompt names what it deploys.
  - `deploy` has no `override`: an agent never takes over someone else's lock. `release_lock` only releases the caller's own lock.
  - A target with `mcp: false` in the configuration refuses all three tools; reading stays allowed.
- State-changing tools carry `_meta["anthropic/requiresUserInteraction"]: true`, so Claude Code asks the human on every call, in every permission mode.
  Other clients confirm in their own way; the server relies only on its own checks.
- Deployments started through MCP carry `actorDetail: "via MCP"`, which the UI and GitHub show next to the user.
  Every state-changing tool call also writes an audit event `mcp.call` with the tool name and arguments.
- Deployment logs go to the agent like they go to the UI: whoever may read a log may hand it to an agent.
- `SIMPLECD_MCP_CLIENT_ID` switches the endpoint on; empty means `/mcp` and the metadata answer `404`.

## Consequences

- Agents act with at most the rights of the person who logged in, and role changes take effect with the next access token instead of the next login.
- Admins create one more Keycloak client, give it the realm's default scopes so the access token carries the `simple-cd` client roles and audience, and list the redirect URIs of the MCP clients their people use.
- No CSRF header is needed on `/mcp`: browsers do not attach bearer tokens on their own, and the endpoint ignores cookies.
  The endpoint still rejects a foreign `Origin`, as the MCP spec requires.
- Against prompt injection, the server guarantees the user's roles, the reviewed plan and the lock rules; the human confirmation depends on the client.
- Deployment logs and diffs reach the model provider of the user's agent; secrets must stay out of executor output in the first place.
- The plan digest also closes a gap in the UI, where `confirm: true` can confirm a diff that changed after the dialog opened; the UI adopts it in a later change.
- simple-cd now speaks a protocol whose spec still changes; new revisions need follow-up work.
- Admin tools (audit log, roles), preview teardown and live events stay out; an agent polls `get_deployment` for progress.
