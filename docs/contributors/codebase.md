---
title: Codebase
parent: Contributors
nav_order: 2
---

# Codebase
{: .no_toc }

1. TOC
{:toc}

## Repository layout

| Path | Content |
|---|---|
| `cmd/simple-cd` | the server command: `serve`, `validate`, `migrate`, reads all `SIMPLECD_*` settings |
| `cmd/simple-cd-executor` | the executor command: reads `SIMPLECD_SPEC` and runs one deployment; `simple-cd-executor agent` runs the target agent |
| `internal/` | all Go packages, see below |
| `web/` | the React UI (Vite, TypeScript); `web/embed.go` embeds `web/dist` into the server |
| `cd-publish/` | the GitHub Action: `action.yml`, `publish.sh` and its tests `test.sh` |
| `deploy/helm/simple-cd` | the Helm chart of simple-cd |
| `deploy/helm/simple-cd-agent` | the Helm chart of a target agent, one release per Helm target |
| `deploy/terraform/` | the Terraform modules `vault` (once per Vault) and `target` (once per target), and `examples/complete` |
| `ansible/` | the Ansible collection `mtze.simple_cd` with the role `compose_agent` for Compose target agents |
| `build/` | Dockerfiles of the server and the two executor images |
| `dev/` | local stack: `compose.yaml` (Postgres, Keycloak), `keycloak-realm.json`, `config.yaml`, `seed/` |
| `e2e/` | the [end-to-end test](testing.md#end-to-end-test): kind config, manifests, `up.sh`/`down.sh`, the fake GitHub API, a test chart and `e2e_test.go` |
| `docs/` | this site (Jekyll, just-the-docs), the draw.io UML views in `docs/architecture/uml` and the PlantUML dynamic views |
| `.github/workflows/` | CI, image builds and the docs deployment |
| `Makefile` | common tasks, `make help` lists them |
| `AGENTS.md`, `CLAUDE.md`, `.claude/skills/` | instructions and step-by-step skills for coding agents, see [Working with coding agents](index.md#working-with-coding-agents) |

## Packages

The packages form layers: `api` and `worker` call `core`, which holds the rules and uses `store`; `ingest` turns webhooks into artifacts.
The [component diagram](../architecture/index.md#components) shows the same from above.

| Package | Responsibility |
|---|---|
| `config` | parses and validates the target configuration (`Parse`, `Validate`), applies defaults, and `Holder` reloads the file every 10 seconds, keeping the last good version and the last error. `fragments.go` merges project fragments into it one by one (`merge`), each with its own last good version and a receipt |
| `repoconfig` | what a repository contributes: `.cd.yaml` (`ParseRepoConfig`), `deploy.json` (`ParseManifest`), image references, placeholders (`Render`, `RenderSet`), the values merge (`Merge`) and the Compose checks (`CheckCompose`). Pure functions shared by server and executor. |
| `core` | the domain rules: permissions (`AccessFor` gives the role groups per permission, `PermissionsFor` checks a user against them), target status (`TargetStatus`), slots, preview namespaces and labels, readiness (`Readiness`), the diff snapshot, `PlanDeploy`, `Deploy`, `AutoDeploy`, the waiting place (`ProcessQueue`), `ReleaseLock`, `SetMaintenance`, preview teardown and `BuildSpec`, which turns a deployment into the executor's input. `ErrAgentOffline` refuses deploys to an offline target agent; `drift.go` compares a target agent's install state with the last successful deployment. |
| `store` | Postgres access with `pgx`: embedded SQL migrations, artifacts, deployments, the waiting place, target state, lock history, previews, audit events, sessions. `WithTx` runs a function in a transaction; `LockTargetState` takes the row lock that serializes all decisions about one target. Change events go out with `pg_notify`, `Listen` receives them on every replica. |
| `ingest` | handles `workflow_run` and `pull_request` webhooks: rejects forks and unknown repositories, downloads `deploy.json`, derives the source, snapshots `.cd.yaml` and the files it names, checks the registry, stores the artifact and triggers auto-deploy |
| `github` | the GitHub App client: webhook signature check, App JWT, cached installation tokens, artifact download, file reads, PR lookup, tag check, and the `Reporter` that mirrors deployments to GitHub |
| `registry` | checks that a digest or chart version exists in an OCI registry with `HEAD /v2/<repo>/manifests/<ref>`, following the token flow; reads credentials from a Docker `config.json` |
| `auth` | Keycloak login: authorization code flow with PKCE, nonce and one-time state in a per-login cookie, sessions in Postgres keyed by the SHA-256 of the cookie, RP-initiated logout, the middleware that loads the user and refreshes its roles with the refresh token cookie, and `BearerUser`, which checks the access tokens of MCP clients, and `AgentVerifier`, which checks the Vault identity tokens of target agents |
| `api` | the HTTP server: JSON API, SSE log stream, the SSE change event stream (`Hub`), webhook endpoint, login routes, health checks, the embedded UI, security headers and CSRF protection. `views.go` shapes the JSON. `mcp.go` is the MCP endpoint for coding agents: read tools run in process through the API routes, state-changing tools call `core` with the MCP rules (plan digest, no lock takeover, `mcp: false`). `agent.go` serves `/agent/v1` for target agents and Admin > Agents. |
| `worker` | background work on the leader replica (Postgres advisory lock): start pending deployments, watch running Jobs, enforce timeouts, store logs, report to GitHub, process the waiting place, retry preview teardowns, apply retention |
| `runner` | starts and watches executor runs. `Kube` creates Jobs over the Kubernetes REST API (no client-go), each as the service account named like its target; `Process` runs the executor as a local process for development. `Agent` (`agent.go`) hands jobs to target agents through `agent_jobs` and fails them when the agent does not pick them up or gets lost; `Switch` routes `agent-<id>` jobs to it and the rest to the push runner. `ConfigFragments` (`fragments.go`) is the `config.FragmentSource` on ConfigMaps, here because it shares the REST client. |
| `executor` | runs one deployment, in a Job or in a target agent: the freeze switches and the target's secret from Vault, then `helm` (deploy and preview teardown), `docker compose` over `ssh` or locally, or `ansible-playbook`. `composepolicy.go` checks the resolved Compose model of a target agent against an allowlist. A tool sees only an explicit environment, never the agent's settings or Vault token. |
| `vault` | the small Vault client over plain HTTP: the layout below `secret/simple-cd/`, Kubernetes, JWT and AppRole logins, KV v2 reads, `sys/capabilities-self`, identity tokens and `sys/health` |
| `agentapi` | the types and constants of the `/agent/v1` protocol that server and target agent share: events, timings, limits, the report |
| `agent` | the target agent: holds the stream, acks and checks each job against its installation, runs the executor in process, ships the log, retries `finish`, and reports capability checks and the install state |
| `diff` | a small line-based unified diff for the confirmation dialog |

## Following a deployment through the code

1. `api.Server.deploy` decodes the request and calls `core.Service.Deploy`.
2. `Deploy` checks `PermissionsFor`, `Readiness`, `RecheckRegistry` and the diff, then in one transaction `LockTargetState`, maintenance, the lock, `InsertDeployment` (the unique index on target and slot rejects a busy slot) and the lock update.
3. `worker.Worker.startPending` loads the pending row, calls `core.BuildSpec` and `runner.Kube.Start`, marks it running and creates the GitHub deployment.
4. In the Job, `executor.Run` logs in to Vault and runs the step for the target type.
5. `api.Server.deploymentLog` streams `runner.Logs` to the browser as Server-Sent Events.
6. `worker.Worker.checkRunning` sees the Job finish, stores status and log with `store.Finish`, updates preview bookkeeping and reports to GitHub.

For a target with a target agent, the path changes:

1. `Deploy` calls `checkAgent` first and fails with `ErrAgentOffline` when no run of the target was seen for 30 seconds.
2. `worker.Worker.startPending` names the job `agent-<id>`; `runner.Switch` passes it to `runner.Agent.Start`, which inserts it into `agent_jobs` and notifies.
3. `api.Server.agentStream` holds the target agent's stream, claims the job with `store.ClaimAgentJob` and sends a `job` event.
4. In the target agent, `agent.Agent.take` acks, `verify` checks the job against the installation, and `execute` runs `executor.RunWith` with the agent's own Vault client.
5. The target agent posts the log to `agentLog` and the result to `agentFinish`; `runner.Agent.Logs` reads `agent_log` for the browser.
6. `worker.Worker.checkRunning` calls `runner.Agent.State`, which returns the result or fails a job whose target agent is gone.

The [sequence diagrams](../architecture/flows.md) show the same steps.

## UI

The UI is a single page app without a router library or state manager:

| Path | Content |
|---|---|
| `web/src/api/` | `client.ts` (fetch wrapper that sends `X-Requested-With`, redirects to login on 401) and `types.ts` (mirrors the [HTTP API](../reference/api.md)) |
| `web/src/pages/` | Projects, Project, Target, Deployment, Admin and Not found |
| `web/src/components/` | target card, deploy dialog, diff view, SSE log viewer, tables, modal, user menu |
| `web/src/lib/` | a small router, `useApi` (polling plus reloads on change events from `events.ts`), the current user context, theme and time helpers |

Keep `web/src/api/types.ts` and `docs/reference/api.md` in sync with `internal/api`.
