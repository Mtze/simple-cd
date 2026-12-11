---
title: HTTP API
parent: Reference
nav_order: 4
---

# HTTP API
{: .no_toc }

The UI talks to the server through this JSON API. All endpoints live under
`/api` and need a session cookie, except the login endpoints, the health
checks and the GitHub webhook.
Target agents use their own routes under `/agent/v1`, see the [target agent protocol](agent-protocol.md).

1. TOC
{:toc}

## Conventions

- Times are RFC 3339 strings in UTC.
- Unauthenticated requests get `401 {"error": "unauthenticated"}`. The UI then
  navigates to `/auth/login?return=<current path>`. With an existing Keycloak
  SSO session the user is back without seeing a login form.
- Requests that change something (`POST`, `PUT`, `DELETE`) must send the
  header `X-Requested-With: simple-cd`. If the request carries an `Origin`
  header, it must match `SIMPLECD_BASE_URL`. Both protect against cross-site
  requests; failures get `403` with `code: "csrf"`.
- Request bodies are JSON, at most 64 KiB, and unknown fields are rejected
  (`400`, `code: "bad_request"`).
- API responses carry `Cache-Control: no-store`.
- Errors use `{"error": "<message>", "code": "<code>"}` plus extra fields
  described per endpoint.
- Every response for a target includes `permissions` and `access`. The UI
  hides controls the user cannot use; the server enforces the same rules.
  `access` lists, per permission, the groups of Keycloak client roles that
  grant it: a user holds the permission with every role of one group. The
  server derives `permissions` from it.

## Error codes

| Status | `code` | Meaning |
|---|---|---|
| 400 | `bad_request` | invalid body or query, or a missing maintenance reason |
| 401 | `unauthenticated` | no valid session |
| 403 | `forbidden` | missing permission |
| 403 | `csrf` | missing `X-Requested-With` header or foreign `Origin` |
| 404 | `not_found` | unknown project, target, artifact, deployment, preview or endpoint |
| 409 | `confirmation_required`, `plan_changed`, `locked`, `maintenance`, `slot_busy`, `agent_offline`, `not_active` | see the endpoints |
| 422 | `not_deployable` | the artifact cannot go to the target, with `reasons` |
| 500 | `internal` | unexpected error, details in the server log |
| 502 | `registry_unavailable` | the registry check before a deploy could not run |

## Types

```ts
type Permissions = { deploy: boolean; override: boolean; maintenance: boolean };

// e.g. deploy: [["platform-admin"], ["project:org/app:developer", "deploy:app-prod"], ...]
type Access = { deploy: string[][]; override: string[][]; maintenance: string[][] };

type TargetStatus = "maintenance" | "deploying" | "locked" | "available";

type Target = {
  id: string;
  project: string;               // "org/app"
  type: "helm" | "compose" | "ansible";
  preview: boolean;
  lockable: boolean;
  lockDurationSeconds: number;
  role?: string;                 // extra Keycloak role required to deploy
  url?: string;                  // where people open the environment (not on preview targets)
  autoDeploy?: { from: ("pr" | "branch" | "release")[]; branches?: string[] };
  status: TargetStatus;
  maintenance?: { reason: string; by: string; since: string };
  lock?: { holder: string; until: string };
  current?: Deployed;            // last successful deploy (non-preview targets)
  active: Deployment[];          // pending or running
  permissions: Permissions;
  agent?: AgentStatus;           // only targets with a target agent
  state?: SlotState[];           // install state the target agent reported, per slot
  access: Access;
};

// The newest run of a target's target agent.
type AgentStatus = {
  online: boolean;               // seen within the last 30 seconds
  lastSeen?: string;
  version?: string;
  host?: string;
  ready: boolean;                // online and every check passed
  checks: { name: string; ok: boolean; detail?: string }[];
};

type SlotState = {
  slot: string;                  // "" or the PR number for previews
  release?: { status: string; revision: number; chart: string; appVersion: string; updated: string };
  workloads?: {
    kind: string;                // Deployment, StatefulSet, DaemonSet or service (Compose)
    name: string; desired: number; ready: number;
    state?: string; health?: string; restarts?: number;   // Compose
    images: string[];            // configured image references
  }[];
  error?: string;
  reportedAt: string;
  drift: string[];               // how the slot differs from its last successful deployment
};

type Deployed = {
  deploymentId: number;
  artifactId?: number;
  sha?: string;
  refName?: string;
  source?: "pr" | "branch" | "release";
  pr?: number;
  prTitle?: string;
  actor: string;
  finishedAt: string;
};

type Deployment = {
  id: number;
  kind: "deploy" | "teardown";
  artifactId?: number;
  targetId: string;
  slot: string;                  // "" or the PR number for previews
  actor: string;                 // username, "auto-deploy" or "system"
  actorDetail?: string;          // GitHub user who triggered an auto-deploy, or "via MCP"
  status: "pending" | "running" | "succeeded" | "failed" | "timed_out";
  error?: string;
  createdAt: string;
  startedAt?: string;
  finishedAt?: string;
  revision?: number;             // Helm revision a target agent reported after a successful deploy
  artifact?: ArtifactBrief;
};

type ArtifactBrief = {
  id: number; repo: string; sha: string; source: "pr" | "branch" | "release";
  refName: string; pr?: number;
  prTitle?: string;              // title of the pull request, kept current by pull_request webhooks
  prUrl?: string;                // the pull request on GitHub
};

type Artifact = ArtifactBrief & {
  prClosed: boolean;
  runUrl: string;
  workflow: string;
  triggeringActor: string;
  otherWorkflows: boolean;       // show a warning: several workflows publish for this SHA
  images: { name: string; ref: string }[];
  helmVersion?: string;
  autoDeploy: string[];
  createdAt: string;
  readiness: Record<string, string[]>; // target id -> reasons; [] means deployable
  deployedTo: string[];          // targets where this is the last successful deploy
};

type Preview = {
  id: number; repo: string; pr: number; targetId: string; namespace: string;
  status: "active" | "deleting" | "deleted";
  expiresAt: string; createdAt: string; updatedAt: string;
  orphaned: boolean;             // target no longer in the config
  canTeardown: boolean;
  url?: string;                  // the preview target's url with {pr} filled in, for active previews
};

type User = { username: string; name: string; email: string; roles: string[] };
```

## Endpoints

### `GET /api/me`

```json
{ "user": { "username": "alice", "name": "Alice", "email": "a@x", "roles": ["project:org/app:developer"] },
  "isAdmin": false, "roleRefreshSeconds": 300,
  "configError": "only for platform admins, when the last config reload failed",
  "vaultError": "only for platform admins, while Vault does not answer: Vault unreachable since ..." }
```

`roleRefreshSeconds` says how fast role changes in Keycloak reach the session; `0` means at the next login.
`configError` also names every rejected project fragment and a push target on a server without push runner (`SIMPLECD_EXECUTOR_IMAGE` empty).

### `GET /api/projects`

`[{ "name": "org/app", "role": "developer" | "maintainer" | "", "targets": Target[], "livePreviews": 3 }]`

### `GET /api/projects/{owner}/{repo}`

`{ "name": "org/app", "role": "...", "targets": Target[], "previews": Preview[] }`

### `GET /api/projects/{owner}/{repo}/artifacts?source=pr|branch|release&closed=true`

`Artifact[]`, newest first, at most 100. Without `closed=true`, artifacts of
closed PRs are hidden. `source` is optional; an unknown source gets `400`.

### `GET /api/artifacts/{id}`

`Artifact & { "deployments": Deployment[] }`

### `GET /api/targets/{id}`

`{ "target": Target, "deployments": Deployment[], "lockHistory": LockEvent[] }`
with the last 50 deployments and the last 20 lock events, newest first:

```ts
type LockEvent = {
  id: number; targetId: string; holder: string;
  action: "acquired" | "extended" | "released" | "overridden";
  byUser: string; until?: string; at: string;
};
```

### `GET /api/targets/{id}/plan?artifact={artifactId}`

What the deploy dialog shows before confirming:

```json
{ "targetId": "app-test", "artifactId": 12, "slot": "", "status": "locked",
  "reasons": [], "diff": "--- deployed\n+++ abc1234\n@@ ...", "digest": "3f2a9c0d81b7e645",
  "needsOverride": true, "lockHolder": "bob", "lockUntil": "...", "permissions": { ... } }
```

`diff` is empty when nothing but images changed, for the first deploy in the
slot, or when `reasons` is not empty. `needsOverride` is true when someone else
holds the lock. `digest` names this plan (target, artifact, slot and diff); send
it with the deploy. The plan changes nothing; `artifact` is required (`400`).

### `POST /api/targets/{id}/deployments`

Body `{ "artifactId": 12, "digest": "3f2a9c0d81b7e645", "override": false }`.
`digest` comes from the plan: the deploy goes out only if the plan still holds,
so a deploy in the same slot after the plan was made cannot slip through.
Without `digest`, `confirm: true` says the user saw the diff instead.
`override` takes over someone else's lock (maintainers and platform admins).

- `201` with the `Deployment` (without `artifact`).
- `403` `code: "forbidden"`.
- `404` `code: "not_found"` for an unknown target or artifact.
- `409` with one of:
  - `code: "confirmation_required"`, `diff` (no `digest` and no `confirm`, but the configuration changed)
  - `code: "plan_changed"`, `diff`, `digest` (the `digest` no longer matches; review the new diff and send the new digest)
  - `code: "locked"`, `holder`, `until`
  - `code: "maintenance"`
  - `code: "slot_busy"`
  - `code: "agent_offline"` (the target agent was not seen in the last 30 seconds; the message says since when, and names Vault when it does not answer)
- `422` `code: "not_deployable"`, `reasons: string[]`
- `502` `code: "registry_unavailable"`

### `POST /api/targets/{id}/lock/release`

`204`. The holder, a maintainer or a platform admin. Releasing a target that
is not locked is a no-op.

### `PUT /api/targets/{id}/maintenance`

Body `{ "enabled": true, "reason": "Docker upgrade" }`. `204`. Maintainers and
platform admins. Switching it on without a reason gets `400`.

### `GET /api/events`

Server-Sent Events that tell the UI to reload, so new builds show up without waiting for the next poll:

- `event: change` - `data` is `{"kind": "artifacts", "project": "<owner>/<repo>"}`: the artifact list of the project changed (a new build, a newer run of a commit, or a closed pull request).

The stream starts with the comment `: connected` and sends `: keepalive` every 25 seconds.
Events carry no data beyond the project name; the UI reloads through the normal endpoints.
A slow reader may miss events, and none are replayed after a reconnect, so clients keep polling as a fallback.

### `GET /api/deployments/{id}`

`Deployment` with `artifact` and `target: Target`.

### `GET /api/deployments/{id}/log`

Server-Sent Events:

- `event: log` - `data` is one log line
- `event: status` - `data` is the deployment status
- `event: end` - no more events

For finished deployments the stored log is sent at once, followed by `end`.

### `DELETE /api/previews/{id}`

`202`. Schedules the teardown of a preview. Needs the deploy permission on
the target, or a platform admin. For an orphaned preview (target no longer in
the config) only platform admins may call it, and it only marks the preview as
deleted; the namespace has to be removed by hand. `409` `code: "not_active"` if
the preview is not active, `409` `code: "agent_offline"` if the target agent is offline.

### `GET /api/admin/audit?before={id}` (platform admin)

`AuditEvent[]`, 100 per page, newest first: `{ id, at, actor, action, object, details }`.
Pass the smallest `id` of a page as `before` to get the next page.

### `GET /api/admin/previews` (platform admin)

All live previews including orphaned ones.

### `GET /api/admin/roles` (platform admin)

The Keycloak client roles the configuration uses: `platform-admin`, `viewer`, the two roles of every project and every target `role`.
`clientId` is the OIDC client that holds them.
`realmSettingsUrl` is the realm settings page of the Keycloak admin console, derived from the issuer, or empty when the issuer is not a Keycloak realm.

```json
{
  "clientId": "simple-cd",
  "realmSettingsUrl": "https://keycloak.example.org/admin/main/console/#/main/realm-settings",
  "roles": [{ "name": "project:org/app:developer", "description": "simple-cd: deploy org/app" }]
}
```

### `GET /api/admin/fragments` (platform admin)

The [project fragments](../admin/configuration.md#project-fragments) of the configuration with their receipt; an empty list when there are none or fragments are off.

```ts
type FragmentList = {
  fragments: {
    name: string;      // name of the ConfigMap
    project: string;   // empty when the fragment names none
    targets: number;   // targets of the active content
    accepted: string;  // SHA-256 of the active content, empty when none is active
    error?: string;    // why the current content is not active
  }[];
};
```

### `GET /api/admin/agents` (platform admin)

One row per target with a target agent in the configuration, and one per target agent that connected for a target the configuration does not have (yet), with `configured: false`.
`runs` lists the target agent processes, newest first.

```ts
type AgentList = {
  agents: {
    target: string;
    configured: boolean;
    type?: "helm" | "compose";
    project?: string;
    agent: AgentStatus;
    runs: { target: string; run: string; host: string; slots: number; version: string;
            checks: { name: string; ok: boolean; detail?: string }[];
            connectedAt: string; lastSeen: string }[];
  }[];
  vaultError?: string;           // while Vault does not answer
};
```

### Auth

- `GET /auth/login?return=/path` starts the OIDC login (authorization code with PKCE).
- `GET /auth/callback` finishes it and sets the session cookie.
- `POST /auth/logout` ends the session and returns `{ "logoutUrl": "..." }`, the
  Keycloak end-session URL the UI navigates to. It needs the
  `X-Requested-With: simple-cd` header like the API.

### MCP

- `POST /mcp` the [MCP endpoint](mcp.md) for coding agents, with Keycloak bearer tokens instead of the session cookie.
- `GET /.well-known/oauth-protected-resource` (also with `/mcp` appended) the OAuth protected resource metadata (RFC 9728) that points MCP clients to Keycloak.

### Target agents

`/agent/v1/` serves target agents only.
It takes Vault identity tokens, never cookies or Keycloak tokens, and has no `X-Requested-With` check.
See the [target agent protocol](agent-protocol.md).

### Other

- `GET /healthz` liveness, always `200 ok`.
- `GET /readyz` readiness: `200 ok` when Postgres answers within 2 seconds, else `503`.
- `POST /webhooks/github` GitHub App webhook, verified with
  `X-Hub-Signature-256`. `202` for `workflow_run` and `pull_request` (processed
  in the background), `204` for other events, `401` for a bad signature.
  Bodies up to 5 MiB.
- Every other path serves the UI; unknown paths get the UI's `index.html`.
