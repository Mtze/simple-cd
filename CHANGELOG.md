# Changelog

All notable changes to this project are documented in this file.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Chart value `vault.tokenReview`: for a Vault outside the cluster it binds `system:auth-delegator` to the server's and the executor service accounts, so Vault can review their Kubernetes auth logins. The end-to-end test runs with it.
- Live updates: the project page reloads its artifacts as soon as a new build arrives, through `GET /api/events` (Server-Sent Events) fed by Postgres `NOTIFY`, so it works across replicas. Polling stays as a fallback.
- Pull request artifacts show the pull request title and link to the pull request. Renames arrive with the next `pull_request` webhook.
- The artifact list shows each target as a small chip and has one **Deploy** menu per artifact instead of one button per target, so projects with many targets stay readable.
- Targets take an optional `url`; target cards and live previews (with `{pr}` filled in) get an **Open** button.
- **Access** on the target page lists which Keycloak roles grant deploy, lock takeover and maintenance there, marks the user's own roles and names what is missing; it also shows the auto-deploy rule ([ADR 0013](docs/adr/0013-permissions-as-role-groups.md)). Every target in the API carries these role groups as `access`, and the server derives `permissions` from them. The **Deploy** menu greys out targets that need an extra role the user lacks (`needs deploy:app-prod`), and the deploy dialog names the missing role.
- Admin > Roles lists every Keycloak client role the configuration uses and offers them as a Keycloak partial import file, with a link to the realm settings in the Keycloak admin console (`GET /api/admin/roles`).
- MCP endpoint `POST /mcp` for coding agents such as Claude Code ([ADR 0012](docs/adr/0012-mcp-endpoint-with-keycloak-bearer-tokens.md), `docs/reference/mcp.md`): tools to read projects, targets, artifacts, plans, deployments and logs, and to deploy, release one's own lock and switch maintenance. It speaks MCP revisions `2026-07-28` and `2025-11-25`. Agents log in as a second, public Keycloak client; turn it on with `SIMPLECD_MCP_CLIENT_ID` (chart: `oidc.mcpClientID`), see `docs/admin/agents.md`. The user docs describe workflows for deploying, debugging and comparing targets with an agent. The development realm has the client `simple-cd-mcp`.
- Target field `mcp: false` keeps agents from deploying, releasing locks or switching maintenance on that target.
- Deployments started by an agent show `via MCP` next to the user.
- Target agents ([ADR 0015](docs/adr/0015-target-agents-for-helm-and-compose.md), `docs/admin/target-agents.md`): `simple-cd-executor agent` runs at a Helm cluster or on a Compose VM, connects out to the server under `/agent/v1` (`docs/reference/agent-protocol.md`) with a Vault identity token, runs the deployments of exactly one target and reports its checks and install state. Targets set `agent: true`; Compose targets with an agent default `dir` to `/opt/simple-cd/<id>`. New tables in migration `005_agents.sql`.
- Helm chart `deploy/helm/simple-cd-agent` for one Helm target agent; preview agents create their own `pr-*` namespaces and a `ValidatingAdmissionPolicy` holds them there (Kubernetes 1.30). The executor image now carries the Docker CLI and the Compose plugin, and release images report their version.
- Compose target agents check the resolved Compose model against an allowlist policy before `docker compose up`; `SIMPLECD_AGENT_COMPOSE_ALLOW` pins exceptions by config hash.
- Terraform modules `deploy/terraform/vault` and `deploy/terraform/target` set up Vault and every target ([ADR 0017](docs/adr/0017-setup-with-terraform-modules.md), `docs/admin/terraform.md`). Ansible collection `mtze.simple_cd` with the role `compose_agent` in `ansible/`.
- Admin > Agents (`GET /api/admin/agents`) shows every target agent with host, version, last contact and checks. Target views get `agent` and `state` with drift; the target card shows the agent status and drift, and the deploy dialog warns when the agent is offline or a check failed. MCP `get_target` returns the same fields. Deployments carry the Helm `revision` a target agent reported.
- Project fragments ([ADR 0018](docs/adr/0018-project-fragments-in-configmaps.md), `docs/admin/configuration.md`): with the chart value `configFragments.enabled` (`SIMPLECD_CONFIG_FRAGMENTS=true`) the server also reads projects and their targets from ConfigMaps with the label `simple-cd/config: project` in its own namespace, one project each. So every project can keep its targets in its own Terraform configuration. The server checks each fragment on its own, keeps its last accepted content when a change does not fit, and writes a receipt to the ConfigMap (`simple-cd/accepted`, `simple-cd/error`). **Admin > Fragments** (`GET /api/admin/fragments`) lists them, and `simple-cd validate config.yaml project.yaml ...` checks them in CI.
- Terraform modules `deploy/terraform/project` and `deploy/terraform/keycloak` ([ADR 0018](docs/adr/0018-project-fragments-in-configmaps.md), `docs/admin/terraform.md`). `project` writes a project's fragment, checks the server's receipt and fails the apply with the server's reason, creates the service accounts of push targets and the project's and targets' Keycloak roles, and assigns them to groups. `keycloak` creates both clients, the ID token mapper and the roles `platform-admin` and `viewer`. So one Terraform configuration per project can declare its infrastructure, its targets and its access; `deploy/terraform/examples/project` shows one.
- Module `target`: a typed input with validation for every field of a target entry (`role`, `url`, `lockable`, `lock_duration`, `job_timeout`, `auto_deploy`, `mcp`, `release`, `values`, `preview_ttl`, `host`, `ansible`), Ansible targets, and `vault` is optional: without it the module finds the Vault mounts by their names. `project` is optional too.
- Freeze switches in Vault (`secret/simple-cd/_freeze`, `secret/simple-cd/targets/<id>/_freeze`) stop deployments without the server.
- The server asks Vault's `sys/health` every 30 seconds; `GET /api/me` and `GET /api/admin/agents` carry `vaultError` for platform admins while Vault does not answer.
- An empty `SIMPLECD_EXECUTOR_IMAGE` (chart `executor.enabled: false`) runs the server with target agents only.
- `simple-cd vault jwt-config` turns a cluster's `/openid/v1/jwks` into the PEM keys of a Vault JWT auth mount.
- Release tags push both charts to `oci://ghcr.io/mtze/charts` (`simple-cd`, `simple-cd-agent`).
- Chart value `networkPolicy` (off by default) limits the server pods' egress to DNS and the rules you list.
- Every audit event is also printed as a JSON line on the server's stdout.
- A deploy to a target whose target agent is offline gets `409 agent_offline`; auto-deploys and preview teardowns wait until it is back.
- Role changes in Keycloak reach logged-in users within 5 minutes: the server refreshes the roles of a session with Keycloak's refresh token ([ADR 0014](docs/adr/0014-role-refresh-with-refresh-token-cookie.md)). Set the interval with `SIMPLECD_ROLE_REFRESH` (chart: `oidc.roleRefresh`), `0` turns it off. Role changes appear in the audit log as `auth.roles`.

### Changed

- **Breaking:** secrets left the target configuration ([ADR 0016](docs/adr/0016-secrets-only-in-vault-with-policy-per-reader.md)). `cluster`, `registryCredentials`, `ssh`, `ansible.credentials` and `values: vault:...` are removed; `simple-cd validate` names each one and its new place. Each target's secrets live in one Vault secret `secret/simple-cd/targets/<id>` with the keys `kubeconfig`, `values`, `registry_username`, `registry_password`, `ssh_private_key`, `ssh_known_hosts` and `ssh_user` (mount and prefix: `SIMPLECD_VAULT_KV_MOUNT`, `SIMPLECD_VAULT_PREFIX`, chart `vault.kvMount`, `vault.prefix`).
- **Breaking:** Helm and Compose targets set `agent: true` or `push: true`. Push targets, and every Ansible target, need `defaults.push: true` or `projects.<owner/repo>.push: true`. Compose push targets keep `host`; targets with a target agent must not set it. The target id `default` is refused.
- **Breaking:** the server reads its own secrets (`database_url`, `oidc_client_secret`, `github_private_key`, `github_webhook_secret`, `registry_auth`) from Vault at `secret/simple-cd/server` with the Kubernetes auth role `simple-cd-server` (`SIMPLECD_VAULT_SERVER_ROLE`, chart `vault.serverRole`). The chart has no Kubernetes Secret any more: the values `existingSecret` and `registryAuth` are removed. At start the server refuses a Vault token that could read a target's secret, a root token too.
- **Breaking:** executor Jobs run in the namespace `simple-cd-executors` (chart `executor.namespace`, `SIMPLECD_JOB_NAMESPACE`) with one service account per push target, named like the target, so each Job reads only its own target's secret. `SIMPLECD_EXECUTOR_SERVICE_ACCOUNT` and the chart value `executor.serviceAccount` are removed. The chart's Role now lives in the executor namespace. The executor's Vault defaults are the auth mount `simple-cd-kubernetes` and the role `simple-cd-executor`.
- The deploy plan carries a `digest`, and a deploy may send it instead of `confirm`. When someone deployed to the slot after the plan was made, the deploy fails with `409 plan_changed` and the new diff and digest. The deploy dialog uses it, so a confirmation always covers the diff the user saw.
- simple-cd sessions end with the Keycloak SSO session: after a break longer than Keycloak's SSO Session Idle (30 minutes by default) users log in again. Sessions from before the upgrade end once at their first role refresh.

### Security

- Each executor Job and target agent reads only its own target's secret; this closes the known limit of one Vault role for all executor Jobs, also for Ansible `source: repo`.
- `/agent/v1` accepts only Vault identity tokens with the audience `simple-cd-server`. A target agent checks every job against its installation (target, kind, namespace or directory, registries) and passes none of its own environment to `helm`, `kubectl` or `docker compose`; preview teardowns trust only labels the agent set itself.
- A user disabled in Keycloak loses access within 5 minutes instead of when the session expires. The refresh token lives only in an `HttpOnly` cookie, never in the database.
- `/mcp` accepts only Keycloak access tokens whose `azp` is the MCP client and whose `typ` is `Bearer`, never the session cookie or an ID token. Agents deploy only the plan they showed (by digest and with the artifact's commit and ref), never take over someone else's lock and release only their own; Claude Code asks the user before every change.

## [0.1.0] - 2026-11-20

### Added

- Delivery server in Go with an embedded React UI.
- Target types: Helm (charts from OCI registries), Docker Compose (one file on a VM over SSH) and Ansible playbooks.
- Target configuration in YAML with strict validation, `simple-cd validate` and reload without restart; an invalid file never becomes active and shows a banner to platform admins.
- GitHub App integration: signed `workflow_run` and `pull_request` webhooks, fork rejection, source detection (pull request, branch, release), `.cd.yaml` snapshot per commit, deployments reported to GitHub.
- `cd-publish` GitHub Action that writes and uploads `deploy.json`.
- Readiness checks per artifact and target, including registry existence checks for image digests and chart versions, repeated right before each deploy.
- Confirmation diff of Helm values and Compose files against the last successful deployment.
- Opt-in locks with takeover and history, maintenance mode, one deployment per slot.
- Preview environments: one namespace per pull request, labelled and checked, with a TTL and teardown on PR close.
- Auto-deploy requested in `deploy.json` and allowed by a rule on the target, with a waiting place per slot where the newest artifact wins.
- Keycloak login (OIDC with PKCE), roles from client roles in the ID token: project developer and maintainer, optional target roles, platform admin.
- Executor as a hardened Kubernetes Job that reads its secrets from Vault (Kubernetes auth); a process runner for local development.
- Live deployment logs over Server-Sent Events, stored logs with retention.
- Audit log, retention for artifacts, logs and audit events, leader-elected background worker.
- Helm chart for simple-cd, container images for the server and both executors, CI.
- Documentation site with UML diagrams.
- End-to-end test in a kind cluster with Vault, Keycloak, a local registry and a fake GitHub API (`make e2e-up e2e`), run in CI.
- Docs page "Why simple-cd" with the intended users, reasons, limits and a sourced comparison to Argo CD, Flux, Kargo, Spinnaker, Octopus Deploy, GitHub and GitLab environments, Semaphore UI, Kamal, Coolify and Harness; a short version in the README.
- Screenshots of the UI in light and dark, in the README and the user and admin docs, taken with `make screenshots`.
- README quick start: try it locally, and install on Kubernetes in four steps.
- `AGENTS.md` (imported by `CLAUDE.md`) with the map, commands, rules and security invariants for coding agents, and project skills in `.claude/skills/`: `verify-change`, `e2e`, `security-invariants`, `architecture-diagrams`, `screenshots` and `release`.

### Changed

- **Breaking:** the Helm chart exposes simple-cd with a Gateway API `HTTPRoute` (`httpRoute.*`) instead of an `Ingress`; the `ingress.*` values are gone. The end-to-end test installs the Gateway API CRDs and validates the route.
- Light theme: darker page background, stronger borders and card shadows, and a framed readiness list per artifact, so cards and the targets of an artifact read as groups.
- Target cards in one row keep their buttons on one line at the bottom, whatever the card shows above them.
- `SIMPLECD_REGISTRY_PLAIN_HTTP` for registries without TLS in test setups, and `extraEnv` in the Helm chart.

### Security

Fixes from the security audit of 2026-11-20.

- A push counts as a release only when the tag of that name points at the built commit; before, a branch named like an existing tag was stored as a release and could auto-deploy to release targets.
- The registry existence check only contacts registries on the project's allowlist, follows redirects only within the same host and scheme and fetches tokens only from `https` realms; before, `deploy.json` could make the server send requests to any host.
- Image and chart repositories must follow the OCI name grammar (no `..`), and registry prefixes match whole path components, so `ghcr.io/example` no longer allows `ghcr.io/example-evil/`.
- The `return` target after login refuses control characters and backslashes, which browsers turned into a redirect to another site.
- **Breaking:** login state (`state`, PKCE verifier, nonce) moved from the `auth_requests` table into a 10-minute login cookie, so only the browser that started a login can finish it and anonymous login requests store nothing. Migration `002` drops the table; logins started before the upgrade must be retried.
- **Breaking:** users without any client role of simple-cd can no longer log in; give read-only users a role such as `viewer` (the dev realm gives one to `guest`). The usernames `system`, `auto-deploy` and `github` are refused.
- Log streams normalize carriage returns, so log output cannot forge `status` or `end` events.
- The process runner refuses to start with an `https://` base URL.
- `go-jose` 4.1.6 (three advisories, not reachable from simple-cd).
- Docs: Ansible `source: repo` runs repository code with access to all deployment secrets, and how to end a user's sessions at once.
