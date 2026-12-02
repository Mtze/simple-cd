---
title: Coding agents (MCP)
parent: Administrators
nav_order: 11
---

# Coding agents (MCP)
{: .no_toc }

simple-cd serves an [MCP endpoint](../reference/mcp.md) at `/mcp`.
Coding agents such as Claude Code use it to read projects, artifacts, plans and logs, and to deploy after their user confirms.
The endpoint is off until you turn it on.
How developers use it is in [Using a coding agent](../users/agents.md); the decision behind it is [ADR 0012](../adr/0012-mcp-endpoint-with-keycloak-bearer-tokens.md).

1. TOC
{:toc}

## Turn it on

1. **Keycloak client.** Create the public client `simple-cd-mcp` with PKCE and the loopback redirect URIs, as described in [Keycloak: MCP client](keycloak.md#mcp-client-optional).
   It needs no secret and no roles of its own: the access token carries the user's roles of the `simple-cd` client.
2. **Setting.** Name the client in `values.yaml` and roll out the chart:

   ```yaml
   oidc:
     issuer: https://keycloak.example.org/realms/main
     mcpClientID: simple-cd-mcp
   ```

   Without the chart, set `SIMPLECD_MCP_CLIENT_ID=simple-cd-mcp` ([environment variables](../reference/environment.md)).
   The `HTTPRoute` of the chart already sends `/mcp` and `/.well-known/` to the server.
3. **Check.** Both answers come from the server, without a login:

   ```sh
   curl https://cd.example.org/.well-known/oauth-protected-resource
   curl -i -X POST https://cd.example.org/mcp
   ```

   The first returns JSON with your realm under `authorization_servers`.
   The second returns `401` with a `WWW-Authenticate: Bearer resource_metadata="..."` header; `404` means the setting is empty.
4. **Tell your developers** the URL `https://cd.example.org/mcp` and the client ID, and point them to [Using a coding agent](../users/agents.md).

Locally, `make run` turns the endpoint on with the client `simple-cd-mcp` of the development realm, so `http://127.0.0.1:8080/mcp` works after `make dev-up dev-seed web run`.

## Decide what agents may change

An agent acts with its user's roles and never more.
On top, it is narrower than the UI:

- `deploy` goes out only with the digest of a plan the agent fetched before, plus the artifact's commit and ref.
- An agent never takes over someone else's lock and releases only its user's own lock.
- Claude Code asks the user before every `deploy`, `release_lock` and `set_maintenance`, even when the user allowed the tool.

To keep agents away from a target entirely, for example production, set `mcp: false` on it in the [target configuration](configuration.md):

```yaml
targets:
  - id: app-prod
    project: example/app
    type: helm
    mcp: false        # agents may read this target, but not deploy, release locks or switch maintenance
```

Reading stays allowed, so an agent can still tell what runs on production and why a deployment failed.

## Follow what agents did

- Deployments started through MCP show `alice (via MCP)` in the UI and carry `actorDetail: "via MCP"` in the API.
- Every call of `deploy`, `release_lock` and `set_maintenance` writes the audit event `mcp.call` with the tool name, the arguments and the result, also when the server refused the call.
  Platform admins read it under **Admin > Audit log**.

## Other MCP clients

Any client that speaks MCP revision `2026-07-28` or `2025-11-25` over Streamable HTTP and supports OAuth with a pre-registered client ID works.
Each client logs in through its own loopback redirect URI.
Add that URI to the Keycloak client's **Valid redirect URIs**, with `localhost` and `127.0.0.1`, before people use the client.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `/mcp` answers `404` | `oidc.mcpClientID` / `SIMPLECD_MCP_CLIENT_ID` is empty. |
| Keycloak shows "Invalid parameter: redirect_uri" | The client's redirect URI is missing in **Valid redirect URIs**. Claude Code with `--callback-port 8976` uses `http://localhost:8976/callback`. |
| Login works, but `/mcp` keeps answering `401` | The access token has no `simple-cd` audience or no client role. Give the client the realm's default scopes including `roles`, and check that the user has a role of the `simple-cd` client. Decode the access token and look at `aud`, `azp` and `resource_access.simple-cd.roles`. |
| A tool call fails with "this target does not allow changes through MCP" | The target has `mcp: false`. |
| The agent gets `forbidden` on a lock | It tried to release someone else's lock; only the UI can do that. |
| A request with a browser `Origin` gets `403` | The endpoint refuses other websites; MCP clients send no `Origin`. |
