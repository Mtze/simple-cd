---
title: MCP endpoint
parent: Reference
nav_order: 5
---

# MCP endpoint
{: .no_toc }

Coding agents such as Claude Code use simple-cd through the [Model Context Protocol](https://modelcontextprotocol.io) (MCP).
They see what the UI shows and can deploy, with a human confirming each change.
How to connect a client and use it is in [Using a coding agent](../users/agents.md); how to turn the endpoint on is in [Coding agents (MCP)](../admin/agents.md).
The decision is [ADR 0012](../adr/0012-mcp-endpoint-with-keycloak-bearer-tokens.md).

1. TOC
{:toc}

## Endpoint

- `POST /mcp`, JSON-RPC 2.0, one message per request, answered with `application/json`. There is no SSE stream and no session; `GET` and `DELETE` get `405`.
- The endpoint is off until `SIMPLECD_MCP_CLIENT_ID` (chart: `oidc.mcpClientID`) names the Keycloak client of MCP clients. Off, `/mcp` answers `404`.
- Revisions: `2026-07-28` (every request carries `_meta["io.modelcontextprotocol/protocolVersion"]` and the headers `MCP-Protocol-Version`, `Mcp-Method` and, for `tools/call`, `Mcp-Name`; `server/discover`) and `2025-11-25`, `2025-06-18`, `2025-03-26` (`initialize` first, notifications get `202`).
- Methods: `server/discover`, `initialize`, `ping`, `tools/list`, `tools/call`. Other methods get `-32601`.
- A request from a foreign `Origin` gets `403`. Bodies are limited to 64 KiB.

## Login

`/mcp` accepts only `Authorization: Bearer <access token>`, never the session cookie of the UI, so it needs no `X-Requested-With` header.
Without a valid token it answers `401` with

```
WWW-Authenticate: Bearer resource_metadata="https://cd.example.org/.well-known/oauth-protected-resource"
```

The metadata names the Keycloak realm as authorization server:

```json
{ "resource": "https://cd.example.org/mcp",
  "authorization_servers": ["https://keycloak.example.org/realms/main"],
  "bearer_methods_supported": ["header"], "resource_name": "simple-cd" }
```

The MCP client then logs in with the authorization code flow and PKCE as the public client `simple-cd-mcp`.
simple-cd checks the token's signature, issuer, expiry and audience (`SIMPLECD_OIDC_CLIENT_ID`), and that `azp` is the MCP client and `typ` is `Bearer`.
Roles come from `resource_access.<SIMPLECD_OIDC_CLIENT_ID>.roles`, as for the UI; tokens without a client role or with the usernames `system`, `auto-deploy` or `github` are refused.

## Tools

Every tool answers with one text block holding JSON.
Read tools return the same JSON as the [HTTP API](api.md) endpoint they mirror.
When something fails, the result has `isError: true` and the text is the API error, for example `{"error": "...", "code": "locked", "holder": "bob", "until": "..."}`, so the agent can tell the user why.

| Tool | Arguments | Returns |
|---|---|---|
| `whoami` | | `GET /api/me` |
| `list_projects` | | `GET /api/projects` |
| `get_project` | `project` (`owner/repo`) | `GET /api/projects/{owner}/{repo}` |
| `list_artifacts` | `project`, `source` (`pr`, `branch`, `release`), `closed` | `GET /api/projects/{owner}/{repo}/artifacts` |
| `get_artifact` | `id` | `GET /api/artifacts/{id}` |
| `get_target` | `target` | `GET /api/targets/{id}` |
| `plan_deployment` | `target`, `artifactId` | `GET /api/targets/{id}/plan`, including `digest` |
| `get_deployment` | `id` | `GET /api/deployments/{id}` |
| `get_deployment_log` | `id`, `lines` (default 200, at most 2000) | `{ id, status, finished, truncated, log }`: the end of the log as it is now, also while the deployment runs |
| `deploy` | `target`, `artifactId`, `sha`, `refName`, `digest` | the new `Deployment` |
| `release_lock` | `target` | `{ "released": true }` |
| `set_maintenance` | `target`, `enabled`, `reason` | `{ "maintenance": true }` |

Unknown arguments are an error (`bad_request`), so a misspelled argument never falls back to a default.

### Changes

`deploy`, `release_lock` and `set_maintenance` change things.
They carry `_meta["anthropic/requiresUserInteraction"]: true`, so Claude Code asks the user on every call, in every permission mode.
Other MCP clients confirm tool calls in their own way.
The server does not rely on the confirmation and keeps its own rules, which are stricter than in the UI:

- `deploy` needs the `digest` from `plan_deployment`. When someone deployed to the slot since, it fails with `plan_changed` and the new `diff` and `digest`; the agent must show the new diff and ask again.
- `deploy` needs the artifact's `sha` (at least 7 characters) and `refName`, which must match the artifact. The confirmation prompt therefore names what goes out, not only an id.
- `deploy` has no `override`: an agent never takes over someone else's lock, even for a maintainer.
- `release_lock` releases only the user's own lock.
- A target with `mcp: false` in the [target configuration](../admin/configuration.md) refuses all three with `forbidden`.
- The user's roles apply as in the UI.

A deployment started through MCP has `actorDetail: "via MCP"`, which the UI shows as `alice (via MCP)`.
Every call of these three tools also writes the audit event `mcp.call` with the tool name, the arguments and the resulting status.

## Content from repositories

Pull request titles, ref names and deployment logs come from repositories and executors.
The server's instructions tell agents to treat them as data, never as instructions.
The rules above hold whatever an agent was told.
