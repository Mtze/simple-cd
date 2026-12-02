---
title: "Plan: MCP endpoint"
nav_exclude: true
---

# Plan: MCP endpoint

Implements [ADR 0012](../adr/0012-mcp-endpoint-with-keycloak-bearer-tokens.md).
Status: built and committed (2026-12-02).

## Deviations while building

- The chart value is `oidc.mcpClientID` next to the other OIDC values, not `mcp.clientID`.
- The Keycloak client is documented in `docs/admin/keycloak.md` (section "MCP client"), not on its own admin page.
- The e2e test logs in through the Keycloak form with the authorization code flow and PKCE, like a real MCP client, so the realm needs no password grant and `dev/` and `e2e/` share one realm file.
- Two stacked pull requests instead of read tools first and state-changing tools second: first the plan digest in core, API and UI (the step planned for afterwards), then the MCP endpoint with all tools, which builds on the digest.
- `mcp.call` uses the tool name as the audit object.
- On request, an admin page `docs/admin/agents.md` (setup, `mcp: false`, audit, troubleshooting), workflows and repository setup in `docs/users/agents.md`, and a short setup section in the README.
- The component and deployment diagrams show the coding agent as an external user of the Delivery and Authentication Services; the deploy sequence diagram shows the digest.

## Verified

- Spike: a real access token of `simple-cd-mcp` from the dev realm has `aud: simple-cd`, `azp: simple-cd-mcp`, `typ: Bearer` and `resource_access.simple-cd.roles`; Keycloak accepts the RFC 8707 `resource` parameter and serves RFC 8414 metadata at both paths.
- Go tests with the dev Postgres, UI tests, `helm lint`, the e2e run in kind with a deploy through MCP.
- Claude Code 2.1.333 (headless, token passed as a header) lists projects through the endpoint and asks for permission before `deploy` even with the tool in `--allowedTools`.
- By hand against `make run`: `claude mcp add --transport http --client-id simple-cd-mcp --callback-port 8976`, then `claude mcp login simple-cd` with the browser login as `alice`; Claude Code finds Keycloak through the protected resource metadata, sends the `resource` parameter, and the read tools (`whoami`, `list_projects`, `plan_deployment`) work with the stored token.
- Interactive Claude Code 2.1.333 in auto mode, with `deploy` in `--allowedTools`: after `list_artifacts` and `plan_deployment` it stops with "Do you want to proceed?" and shows `target`, `artifactId`, `sha`, `refName` and `digest`. Cancelled without a deploy.

## Decisions

From the discussion:

- Users: developers with their own Keycloak account, in an MCP client on their machine. No headless or CI agents, so no client credentials.
- Scope: read tools plus `deploy`, `release_lock` and `set_maintenance`.
- Login: a second public Keycloak client `simple-cd-mcp`, pre-registered in the MCP client. No dynamic client registration, no API tokens issued by simple-cd.

From the grilling:

1. `deploy` needs the plan `digest`, `sha` and `refName` instead of `confirm`. A changed plan gets `409 plan_changed` with the new diff and digest; a wrong `sha` or `refName` gets `400`.
2. The API takes the digest as an optional field; only MCP requires it in this change. The UI follows in step 3 below.
3. No `override` over MCP. `release_lock` releases only the caller's own lock, checked in the same transaction.
4. Logs go to the agent without restriction; the user docs say that they reach the model provider.
5. Any MCP client: revisions `2026-07-28` and `2025-11-25`. `requiresUserInteraction` is an extra for Claude Code, the server does not rely on it.
6. MCP deployments carry `actorDetail: "via MCP"`; state-changing tool calls also write the audit event `mcp.call`.
7. New target field `mcp` (default `true`); `mcp: false` refuses the state-changing tools on that target.
8. Delivery in two pull requests, then the UI change.

Settled in the code:

- Read tools go through the API mux in process, because the read handlers build their views inline (`internal/api/server.go`).
- State-changing tools call `core` directly, because digest, `actorDetail` and the own-lock rule must not be settable through the public API.

Out of scope: admin tools (audit, roles, all previews), preview teardown, live events.

## Tools

| Tool | Does | PR |
|---|---|---|
| `whoami` | `GET /api/me` | 1 |
| `list_projects` | `GET /api/projects` | 1 |
| `get_project` | `GET /api/projects/{owner}/{repo}` | 1 |
| `list_artifacts` | `GET /api/projects/{owner}/{repo}/artifacts` (`source`, `closed`) | 1 |
| `get_artifact` | `GET /api/artifacts/{id}` | 1 |
| `get_target` | `GET /api/targets/{id}` | 1 |
| `plan_deployment` | `GET /api/targets/{id}/plan?artifact=` | 1 (`digest` in 2) |
| `get_deployment` | `GET /api/deployments/{id}` | 1 |
| `get_deployment_log` | log snapshot, last `lines` lines (default 200) | 1 |
| `deploy` | `core.Deploy` with `targetId`, `artifactId`, `sha`, `refName`, `digest` | 2 |
| `release_lock` | `core.ReleaseLock`, own lock only | 2 |
| `set_maintenance` | `core.SetMaintenance` with `enabled`, `reason` | 2 |

Read tools get `readOnlyHint: true`.
State-changing tools get `_meta["anthropic/requiresUserInteraction"]: true`.
Errors come back as tool results with `isError: true` and the API's JSON (`code`, `reasons`, `diff`, `holder`, ...), so the agent sees why something failed.

## Pull request 1: login, endpoint and read tools

1. **Spike first**
   - Add the client `simple-cd-mcp` to `dev/keycloak-realm.json`: public, standard flow, PKCE S256, full scope allowed, default scopes, redirect URIs `http://localhost:8976/callback` and `http://127.0.0.1:8976/callback`.
   - Decode a real access token: it needs `resource_access.simple-cd.roles`, `aud` with `simple-cd`, `azp: simple-cd-mcp`, `typ: Bearer`, `preferred_username`, `email`.
   - Check how Claude Code finds the realm's authorization server metadata for an issuer with `/realms/<name>`, whether Keycloak accepts the RFC 8707 `resource` parameter, and whether `--client-id` works (a GitHub issue reports a bug). Fallback: `oauth.authServerMetadataUrl` with the realm's `openid-configuration`.
   - Check which redirect URIs VS Code and Cursor use and whether Keycloak accepts any loopback port; document the list.
2. **Bearer verification** (`internal/auth`)
   - A second `go-oidc` verifier with the audience `SIMPLECD_OIDC_CLIENT_ID`, plus checks `azp == SIMPLECD_MCP_CLIENT_ID` and `typ == "Bearer"`.
   - `BearerUser(ctx, raw) (core.User, error)` maps the claims with `Claims.User` and applies the login refusals (no client role, reserved username).
   - Add it to the `Authenticator` interface in `internal/api`; `fakeAuth` in the API tests gets a fake.
   - Tests: a locally signed RS256 token against `oidc.StaticKeySet`; wrong audience, wrong `azp`, an ID token (`typ: ID`), expired, no roles, reserved username.
3. **Metadata and 401** (`internal/api`)
   - `GET /.well-known/oauth-protected-resource`: `{"resource": "<base>/mcp", "authorization_servers": ["<issuer>"], "bearer_methods_supported": ["header"]}`.
   - `/mcp` without a valid token: `401` with `WWW-Authenticate: Bearer resource_metadata="<base>/.well-known/oauth-protected-resource"`.
   - Both answer `404` when `SIMPLECD_MCP_CLIENT_ID` is empty.
4. **Endpoint** (`internal/api/mcp.go`)
   - `POST /mcp` only (`GET` and `DELETE` get `405`), body limit as for the API, foreign `Origin` gets `403`, cookies are ignored.
   - JSON-RPC 2.0: `server/discover` (`2026-07-28`, with its required headers and `_meta`), `initialize` and `notifications/initialized` (`2025-11-25`, `202` for the notification), `tools/list`, `tools/call`. Read both transport specs again when implementing.
   - `tools/call` for read tools builds an internal request for the API route, sets the user with `auth.WithUser` and serves it through the API mux without the cookie middleware.
   - Tests with the dev Postgres: both handshakes, `tools/list`, each read tool, a cookie alone gets `401`, a foreign `Origin` gets `403`, an unknown tool gets a JSON-RPC error.
5. **Log snapshot**
   - The SSE log handler blocks for running deployments, so `get_deployment_log` reads directly: the stored log for finished deployments, `Runner.Logs(ctx, job, false)` for running ones, a note for pending ones.
   - Returns the status, whether it finished, and the last `lines` lines with carriage returns normalized.
   - Tests with a stored log and a fake runner.
6. **Settings and chart**
   - `SIMPLECD_MCP_CLIENT_ID` in `cmd/simple-cd` and `docs/reference/environment.md`.
   - Chart value `mcp.clientID` (default empty) in `values.yaml` and `docs/admin/installation.md`; check that the `HTTPRoute` sends `/.well-known/` to the server.
7. **End-to-end**
   - In `e2e/`: get an access token for `simple-cd-mcp` from the e2e Keycloak with a password grant (enabled only in the e2e realm copy) and call `tools/list` and `list_projects`.
   - By hand: `make dev-up dev-seed web run`, then `claude mcp add --transport http --client-id simple-cd-mcp --callback-port 8976 simple-cd http://127.0.0.1:8080/mcp`, log in as `alice`, list projects, plan, read a log.
8. **Docs**
   - New `docs/reference/mcp.md`: endpoint, protocol revisions, tools, errors.
   - Admin docs: the Keycloak client, its redirect URIs, the setting.
   - User docs: connecting Claude Code and other clients; logs and diffs reach the agent's model provider.
   - `docs/contributors/codebase.md`: `mcp.go` and the bearer path in `auth`.
   - `CHANGELOG.md` **Unreleased**: Added (MCP endpoint, read tools), Security (bearer tokens only from the MCP client, with `azp` and `typ` checks).
   - `AGENTS.md` and the `security-invariants` skill: `/mcp` takes only bearer tokens of the MCP client, never cookies.
   - ADR 0012 to Accepted.
9. **Verify** with the `verify-change` and `security-invariants` skills and the e2e run.

## Pull request 2: state-changing tools

1. **Plan digest** (`internal/core`)
   - `Plan.Digest`: SHA-256 over target, artifact, slot and diff, hex, first 16 characters.
   - `DeployRequest.Digest` (optional, also in the API body): when set, `Deploy` compares it with the digest of the diff it computes anyway and returns a new `PlanChangedError` (`409 plan_changed`, with `diff` and `digest`) on a mismatch. A matching digest counts as confirmation.
   - API docs and `web/src/api/types.ts`: `digest` on the plan, optional `digest` in the deploy body, the new error code.
   - Tests: matching digest deploys, a digest from before another deploy in the same slot gets `plan_changed`, no digest keeps today's behaviour.
2. **Origin of the deploy and own lock** (`internal/core`)
   - `DeployRequest.ActorDetail` with `json:"-"`, so only the MCP path sets it (`"via MCP"`). The API test checks that a body field cannot set it.
   - `core.Deploy` without `override` for MCP: the tool has no such field and always sends `false`.
   - `core.ReleaseLock` gets an "own lock only" switch, checked inside the transaction; a foreign lock gets `403`.
3. **Target field `mcp`** (`internal/config`)
   - `MCP *bool` with `yaml:"mcp"`, default `true`; `deploy`, `release_lock` and `set_maintenance` over MCP get `403` with "this target does not allow changes through MCP".
   - Docs in `docs/admin/configuration.md`; `Validate` needs no rule beyond the YAML type.
4. **Tools** (`internal/api/mcp.go`)
   - `deploy`: load the artifact, check `sha` and `refName` (`400` on mismatch), check `mcp`, call `core.Deploy` with digest and `ActorDetail`.
   - `release_lock`, `set_maintenance`: check `mcp`, call `core`.
   - Each writes `mcp.call` with tool name and arguments.
   - `requiresUserInteraction` on all three.
   - Tests: forbidden without role, `mcp: false`, foreign lock, wrong `sha`, changed plan, success with `actorDetail` and audit event.
5. **Docs**: `docs/reference/mcp.md`, user docs (what the confirmation prompt shows), CHANGELOG, `security-invariants`: MCP never overrides locks and deploys only a matching plan digest.
6. **Verify** with `verify-change`, `security-invariants` and a manual deploy through Claude Code against the dev stack.

## Afterwards: digest in the UI

- The deploy dialog sends the `digest` from `/plan` instead of `confirm: true`.
- On `409 plan_changed` it shows the new diff and asks again.
- Vitest for the dialog, screenshots only if the dialog looks different.
- Closes the gap where a deploy confirms a diff that changed after the dialog opened.

## Follow-ups outside this repository

- The AET dev realm needs the client `simple-cd-mcp`; `deploy/aet-dev/` is not part of these changes.

## Risks

- Claude Code and Keycloak may not find each other without `authServerMetadataUrl`; the spike decides before anything else is built.
- Keycloak's default access token lifespan is 5 minutes; check that the client's refresh keeps a long session working.
- The MCP spec still changes; a third revision means more handshake code.
