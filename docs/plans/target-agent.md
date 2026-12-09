---
title: "Plan: target agents for Helm and Compose"
nav_exclude: true
---

# Plan: target agents for Helm and Compose

Implements [ADR 0015](../adr/0015-target-agents-for-helm-and-compose.md) and builds on [secrets only in Vault](vault-secrets.md) ([ADR 0016](../adr/0016-secrets-only-in-vault-with-policy-per-reader.md)).
Status: draft after two reviews (2026-12-05), setup moved to Terraform modules, nothing built.

## Goal

A platform admin adds a Helm or Compose target with Terraform:

1. The admin adds one module block to the Terraform configuration and applies it. That creates the agent's identity in Vault, installs the agent in a Helm cluster and adds the target to simple-cd's configuration. A Compose target also needs the commands the module prints for the VM.
2. Admin > Agents shows live whether the configuration is loaded, the target agent is connected and its checks pass.

From then on the target agent holds a connection to the server, runs the target's deployments and reports the state of the install: release status, ready workloads, running image digests.

## Decisions

- The target agent is the recommended way for Helm and Compose targets. Push through an executor Job stays: a target sets either `agent: true` or `push: true`; neither is a validation error that recommends `agent: true`. Ansible targets stay push only.
- **One target, one agent.** The agent is named like the target and serves only that target. Shared agents for several targets can come later as `agent: <name>` without breaking anything.
- **Name:** target agent in prose and in the terminology table, to keep it apart from coding agents and the MCP endpoint. Config key `agent`, API paths `/agent/v1/`.
- **Connection:** Server-Sent Events from the server to the agent, plain HTTP `POST` from the agent to the server. No gRPC: no new dependencies, and SSE already works through the Gateway for the UI.
- **Secrets and identity only in Vault:** the agent reads its target's secrets from Vault and proves who it is with a Vault identity token. simple-cd issues no tokens of its own.
- **Install state:** the agent reports the state of its target, not only during deployments.
- **Setup with Terraform:** two modules built on the Vault, Kubernetes and Helm providers create everything a target needs ([ADR 0017](../adr/0017-setup-with-terraform-modules.md)). simple-cd gets no provider of its own: the target configuration stays a file in Git ([ADR 0002](../adr/0002-target-config-in-git.md)), which Terraform renders.
- **No setup assistant for now:** Terraform replaced the commands it would have printed. Admin > Agents shows the live status of a new target. A form that writes the module block can follow after the AET rollout, see [Checking a new target](#checking-a-new-target).

## Target configuration

```yaml
targets:
  - id: app-test
    project: example/app
    type: helm
    agent: true
    namespace: app

  - id: prompt-dev
    project: prompt-edu/prompt
    type: compose
    agent: true
```

- `agent: true` on Helm and Compose targets; Ansible targets cannot set it.
- A Compose target with an agent may leave out `dir`; it defaults to `/opt/simple-cd/<target-id>`.
- Secrets of the target live at `secret/simple-cd/targets/<target-id>` in Vault, the same path as for push targets; inline `values` stay.
- Revoking an agent happens in Vault (disable the entity or its alias). Removing the target from the configuration also refuses it; its running job fails with "target removed from the configuration".

## Identity and Vault

Every agent is a Vault entity `simple-cd-agent-<target-id>` with the metadata `target=<target-id>`. Its alias is the JWT `sub` or the AppRole `role_id`. All names carry the prefix `simple-cd`, because the Vault is shared with others.

| | Helm cluster | Compose VM |
|---|---|---|
| Once per cluster or VM | A JWT auth mount `simple-cd-jwt-<cluster>` with the cluster's service account signing keys as PEM and its issuer, so Vault needs no access to the cluster. Vault only takes PEM, so `simple-cd vault jwt-config <cluster>` reads the cluster's JWKS on stdin (`kubectl get --raw /openid/v1/jwks`) and prints the PEM keys for the `clusters` variable of the `vault` module. | nothing |
| Per target | entity, alias, and a JWT role `<target-id>` with `user_claim=sub`, `bound_subject=system:serviceaccount:simple-cd-agent-<target-id>:simple-cd-agent` and `bound_audiences=vault` | entity, alias, and a role `<target-id>` on the AppRole mount `simple-cd-approle` |
| What lives at the target | nothing extra: a projected service account token with audience `vault` | `role_id` and `secret_id` in one file, mode 0600. The one credential that cannot live in Vault; Vault issues and revokes it. |

- The `vault` Terraform module creates the mounts, the `target` module everything per target, see [Terraform](#terraform). Removing a target's module block deletes its entity, and a running agent token loses access at once, because the policy template no longer resolves.
- Policy `simple-cd-agent` (template): read `secret/data/simple-cd/targets/{{identity.entity.metadata.target}}`, the freeze switches, and `identity/oidc/token/simple-cd-agent`. An entity without the metadata reads nothing.
- **AppRole address binding** (`secret_id_bound_cidrs`, `token_bound_cidrs`) is optional and off by default. Vault sees the address of a proxy, load balancer or NAT in between, not the VM's, and `token_bound_cidrs` breaks running tokens when the outgoing address changes. The `target` module takes it as `approle_cidrs`, for VMs that Vault sees directly.
- **Towards the server:** the agent fetches an identity token from `identity/oidc/token/simple-cd-agent` (15 minutes, audience `simple-cd-server`) with the claim `simple_cd_target` from the entity metadata, and sends it as `Authorization: Bearer`. The server reads the issuer from Vault's discovery document at `VAULT_ADDR` and loads the keys with `oidc.NewRemoteKeySet`, because Vault's own `api_addr`, which the tokens carry as issuer, may differ from the address the server uses. It checks signature, issuer, audience and expiry, and refuses a token whose `simple_cd_target` is empty or names no agent target: an entity without the metadata gets a valid token with an empty claim. The server needs no Vault token for this: the keys are public.
- When the identity token of an open stream expires, the server closes the stream and the agent reconnects with a fresh one. A revoked entity is out within 15 minutes.
- An agent whose target is not in the configuration yet may connect: Admin shows it as "connected, waiting for configuration", and it gets no jobs. So the order of configuration and installation does not matter.
- **Key rotation:** when a cluster rotates its signing key, logins fail until the new key is in Vault. Run `jwt-config` again while the cluster publishes both keys and apply; the mount takes a list. Where Vault reaches the cluster's JWKS, `jwks_url` removes this step, and the docs show it.
- With static keys Vault asks no TokenReview, so a stolen projected token works until it expires. That is why it lives 10 minutes.

## Protocol

Shared types in `internal/agentapi`. All under `/agent/v1/`, JSON, bearer identity token, mounted outside `s.Auth.Middleware` and the CSRF check (`internal/api/server.go:78`) like `/mcp`. No cookie is ever accepted there.

| Request | Purpose |
|---|---|
| `GET /agent/v1/stream` | Held SSE stream. Query: `version`, `host` (host name), `run` (random id drawn at process start), `slots` (jobs the agent runs at once). Events: `target` (namespace, directory, preview flag; at connect and on config change; empty while the target is not configured), `job` (claim id, spec, deadline), `cancel` (job id), `ping` (ids of the jobs the server counts as active for this run) at connect and every 15 seconds. The server closes the stream when the identity token expires. |
| `POST /agent/v1/report` | Capability report and install state, on connect, on change and every 60 seconds. |
| `POST /agent/v1/jobs/{id}/ack` | Takes a claimed job. Succeeds only within 15 seconds of the claim; the agent starts a job only after `200`. |
| `POST /agent/v1/jobs/{id}/log?offset=<n>` | Appends a log chunk at a byte offset; a retried chunk is ignored. |
| `POST /agent/v1/jobs/{id}/finish` | `{succeeded, message, revision}`. Final, idempotent per claim. `revision` is the Helm revision after a successful deploy. |

- **Instance:** one agent process, keyed by `run`; `host` is for people. When a run connects, the server fails the unfinished jobs of older runs with the same target and host: "the target agent restarted during the deployment (host <host>), the target may be half deployed". Without this, a restarted container keeps its host name, looks alive, and its dead job hangs until the worker's timeout.
- **Stream lifetime:** the stream ends at token expiry, at most 15 minutes. After a clean close the agent reconnects at once with a fresh token; after errors it backs off from 1 to 30 seconds with jitter. A newer stream of the same run replaces the older one: the older replica's `last_seen` update matches no row and it closes its stream. Stream handlers also watch a shutdown context, because `http.Server.Shutdown` does not end them (`cmd/simple-cd/main.go:203`).
- **Presence:** the replica holding a stream updates `agent_status.last_seen` every 10 seconds. A target agent is online while `last_seen` is younger than 30 seconds.
- **Dispatch:** the replica holding a stream tries to claim at connect, on every `ping` and when woken. `Start` sends a `pg_notify` with the target id (`store.Event` gets `Target`); `Listen` wakes that target's streams through channels with one buffered slot, so wakes coalesce and never block. Agent events go to this wake registry, not to the UI's `Hub`. The notify only shortens the wait: it is best effort (`internal/store/events.go:23`), so the claim at every `ping` is what guarantees pickup.
- **Claim:** one statement with `FOR UPDATE SKIP LOCKED` takes the oldest unfinished job of the target that is unclaimed, or claimed more than 15 seconds ago without ack, while the run holds fewer unfinished claims than its `slots`. It writes a new claim id. The server derives free slots from `agent_jobs`; the agent only states its capacity. A replica claims only for targets in its loaded configuration.
- **Ack:** sets `acked_at` only if the claim matches, the job is not done and the claim is younger than 15 seconds or already acked. A repeated ack returns `200`, a stale one `410`. Ack and re-claim cannot both win, so no job runs twice. An agent at its local slot limit does not ack.
- **Cancel:** every job request carries the claim id. Requests for a job that is done or claimed by another run get `410 Gone`, and the agent stops the job. `cancel` stops it at once. The job list in `ping` catches a cancel missed while the stream was down: the agent stops every running job missing from it.
- **Late finish:** a finish for a job the server already failed gets `410`. The server appends "the target agent reported <result> after the deployment had failed" to the log and audits `agent.late_finish`. The deployment keeps its status (`store.Finish` only updates active rows, `internal/store/deployments.go:125`); drift in the install state shows what runs.
- The deadline in the `job` event is `agent_jobs.deadline`, set at insert to `now() + jobTimeout`, so agent and worker stop at about the same moment.
- **Versions:** the protocol version is in the path, and every job carries the minimum agent version its spec needs. The agent decodes specs with unknown fields refused and reports "update the target agent" instead of running half a spec. The server refuses agents below its minimum with `426`; agents accept older servers, so the usual order (server first, then agents) works. The server supports agents of the previous minor release, and Admin > Agents marks outdated ones. The agent chart's version follows the version of the `target` module, so one bump of the module `ref` and one apply update all Helm agents; a Compose VM gets a new `docker run`. Agents never update themselves: the server must not choose the code that runs at a target.
- **Limits:** 256 KiB per report and per log chunk, 2 MiB of log per job, enforced by the server.
- The Gateway must allow streams of 15 minutes; `ping` keeps idle timeouts above 15 seconds happy.

## Install state

What the agent reports (for a preview target per preview namespace):

| Helm | Compose |
|---|---|
| status, revision, chart, app version, last deployed: `helm history <release> --max 1 -o json` (never `helm status -o json`, which contains the values and the manifest) | per service: container state, health, restarts (`docker compose ps --format json`) |
| per Deployment, StatefulSet and DaemonSet of the release: desired and ready replicas and the configured images, read with `kubectl get ... -o jsonpath` | configured image per service (`docker inspect`, `.Config.Image`) |

- kubectl still receives whole objects; the jsonpath keeps environment values out of the agent's parser and the report. Values, notes, environment variables, labels and annotations never leave the target.
- Every spec carries `images`, the artifact's image references (`executor.Spec` gets the field, `core.BuildSpec` fills it for every type).
- **Drift:** a workload runs an image of the artifact's repositories at another digest than the last successful deployment, or the Helm revision is ahead of the one reported at that deployment's `finish`. Images of other repositories (sidecars, databases from chart dependencies) are listed but never count as drift.
- The comparison uses the configured image string, which simple-cd pins by digest, not the runtime's `imageID`: that one differs between runtimes and for multi-arch images and would report false drift.
- Drift is shown, never blocks a deploy. A release in `pending-*` shows as stuck.
- The server stores the last report per target and slot (`agent_target_state`). The deployment page shows the state during a deployment too, so "pods not ready yet" is visible before Helm's timeout. Push targets report no state.

## Terraform

Two modules in `deploy/terraform/`, see [the Vault plan](vault-secrets.md#terraform-modules) for `vault`. A complete configuration:

```hcl
module "simple_cd_vault" {
  source             = "github.com/mtze/simple-cd//deploy/terraform/vault?ref=v0.2.0"
  kubernetes_host    = "https://k8s.example.org:6443" # the cluster that runs simple-cd
  kubernetes_ca_cert = file("simple-cd-cluster-ca.pem")
  clusters           = { aet-dev = { pubkeys = [file("aet-dev-sa.pem")] } }
}

module "app_test" {
  source     = "github.com/mtze/simple-cd//deploy/terraform/target?ref=v0.2.0"
  providers  = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault      = module.simple_cd_vault
  server     = "https://cd.example.org"
  id         = "app-test"
  project    = "example/app"
  type       = "helm"
  cluster    = "aet-dev"
  namespace  = "app"
  registries = ["ghcr.io/example"]
  config     = { lockable = true, url = "https://app.test.example.org" }
}

module "prompt_dev" {
  source     = "github.com/mtze/simple-cd//deploy/terraform/target?ref=v0.2.0"
  vault      = module.simple_cd_vault
  server     = "https://cd.example.org"
  id         = "prompt-dev"
  project    = "prompt-edu/prompt"
  type       = "compose"
  registries = ["ghcr.io/prompt-edu/prompt"]
}

resource "helm_release" "simple_cd" {
  name   = "simple-cd"
  chart  = "oci://ghcr.io/mtze/charts/simple-cd"
  values = [yamlencode({ config = {
    defaults = { registries = ["ghcr.io/example/"] }
    targets  = [module.app_test.config, module.prompt_dev.config]
  } })]
}
```

The `target` module:

- **Vault:** the entity `simple-cd-agent-<id>` with the metadata `target`, its alias, and the JWT role (Helm) or the AppRole (Compose), all with the `simple-cd-agent` policy.
- **Helm cluster:** the agent namespace and the target namespace with their Pod Security labels and the `simple-cd-agent` release, through the `kubernetes` and `helm` providers of that cluster. `create_namespace = false` leaves the target namespace to someone else, for example a Rancher project. `install = false` creates nothing in the cluster and returns the `helm upgrade --install` command instead, for clusters Terraform does not reach.
- **Compose VM:** nothing on the VM. The output `vm_setup` holds the commands from [Compose VM](#compose-vm) with the `role_id` filled in.
- **Configuration:** the output `config` is the target's entry; `config` as input adds the optional fields (`lockable`, `role`, `url`, `autoDeploy`, `preview`). The server's `Validate` stays the authority when it loads the result.
- **Push targets** use the module with `agent = false`: it creates nothing in Vault and returns the entry with `push: true`.

An installation that does not manage the simple-cd release with Terraform writes the `config` outputs into its configuration file another way.
Keycloak roles stay where the realm is managed; the docs show the two resources of the Keycloak provider.

## Checking a new target

- **Before the apply:** the CI of the Terraform repository renders the `config` outputs into a file and runs `simple-cd validate` on it, the same `Validate` the server runs.
- **After the apply:** Admin > Agents has one row per agent target: configuration loaded, agent connected (also before the configuration, see above), capability checks. This is the place to look when a new target does not deploy.
- **Compose VM:** the module's `vm_setup` output holds the commands with the right names.

Postponed until after the AET rollout, and only if copying the module block turns out tedious: a setup assistant (Admin > Targets > New, `POST /api/admin/target-setup`, `simple-cd target new`) with a form that validates a new entry against the running configuration and prints the module block. It would store nothing and change nothing.

## Server

- **Migration `005_agents.sql`:**
  - `agent_jobs`: `deployment_id` (primary key), `target`, `spec` (jsonb), `deadline`, `min_agent_version`, `claimed_by` (run), `claim`, `claimed_at`, `acked_at`, `done`, `succeeded`, `message`, `revision`.
  - `agent_log`: `deployment_id`, `offset`, `data`, primary key `(deployment_id, offset)`.
  - `agent_status`: `target`, `run`, `host`, `slots`, `stream`, `version`, `capabilities` (jsonb), `last_seen`, primary key `(target, run)`.
  - `agent_target_state`: `target`, `slot`, `report` (jsonb), `reported_at`, primary key `(target, slot)`.
- **`runner.Agent`** implements `runner.Runner` and holds the `config.Holder`:
  - `Start` inserts the job with `ON CONFLICT DO NOTHING` (`ErrExists` after a worker restart) and notifies.
  - `State` fails a job with one `UPDATE ... WHERE NOT done`, so it races cleanly with `finish`: target gone from the configuration: "target removed from the configuration"; not acked within 5 minutes: "target agent did not pick up the deployment (last seen ...)"; acked and the run not seen for 5 minutes: "target agent lost (host ..., last seen ...)". Otherwise the agent's result.
  - Lost counts from the later of `last_seen` and the first successful `State` call after 30 seconds without one, so a new worker leader, a server rollout or a Postgres failover fails nothing. `runner.Agent` has no hook into the worker's leadership (`internal/worker/worker.go:75`), so it measures the gap itself. All times come from Postgres `now()`.
  - `Logs` reads `agent_log`; follow reads chunks from the next expected offset once per second until done.
  - `Delete` marks the job done and notifies, which sends `cancel`.
  - Retention deletes `agent_status` rows not seen for 7 days, and the `agent_jobs` and `agent_log` rows of deployments finished more than a day ago; the worker has copied their log by then.
- **No deploys to an offline agent:** `core.ErrAgentOffline` when no run of the target was seen for 30 seconds. A manual deploy gets `409` with "target agent offline since ...". An auto-deploy goes to the waiting place, and `ProcessQueue` leaves it there until the agent is back. A preview teardown waits like on a busy slot. Without this, a deployment would hold the slot and the lock for 5 minutes and fail, and three failed teardowns abandon a preview for good (`internal/worker/worker.go:270`).
- **`runner.Switch`** holds an optional push runner and `runner.Agent`. `runner.Job` gets an `Agent` flag that `worker.start` sets from the target. Agent jobs are named `agent-<id>`, push jobs keep `simple-cd-<id>`, so `State`, `Logs` and `Delete` route by prefix. The 120 KiB spec check moves from `runner.Kube` into `Switch`.
- **Agent-only servers:** `newRunner` (`cmd/simple-cd/main.go:227`) builds `Switch` without a push runner when `SIMPLECD_EXECUTOR_IMAGE` is empty, and the chart then leaves out the executor namespace and its service accounts. A push target on such a server is a configuration error in the admin banner.
- **`core.BuildSpec`** gives agent targets no secret paths; the agent derives `targets/<own target>` from its Vault identity, so the server cannot point it elsewhere.
- **Running while queued:** the worker marks a deployment running when it hands it to the runner (`worker.go:157`). The deployment page shows "waiting for the target agent" while the job is unacked; this lasts seconds, because deploys to an offline agent are refused, and the 5-minute pickup timeout bounds the rest.
- **Audit:** `agent.connected`, `agent.claimed`, `agent.finished`, `agent.late_finish` with target, host, run and source address.

## Target agent

A new command in the executor binary: `simple-cd-executor agent`.

- Settings: `SIMPLECD_AGENT_SERVER`, `VAULT_ADDR`, `SIMPLECD_AGENT_VAULT_AUTH` (`jwt:<mount>/<role>` or `approle:<mount>:<file>`), `SIMPLECD_AGENT_REGISTRIES` (allowed registry prefixes), `SIMPLECD_AGENT_SLOTS` (default 2, so a preview target can deploy several pull requests at once), `SIMPLECD_AGENT_PREVIEWS` (Helm, allows preview namespaces and teardowns), `SIMPLECD_AGENT_NAMESPACE` (Helm, the target namespace), `SIMPLECD_AGENT_DIR` (Compose, default `/opt/simple-cd/<target-id>`), `SIMPLECD_AGENT_COMPOSE_ALLOW` (Compose, exceptions), `SIMPLECD_AGENT_CA_FILE` (optional). The target id comes from Vault, not from a setting.
- **Runs jobs in process:** `executor.Run` in a goroutine with its own context, `HOME`, secrets directory and registry config. `runner.Process` is not reused: it kills with SIGKILL and orphans `helm` and `docker`, writes secrets to disk, never cleans up and passes the whole environment on.
- **Explicit child environment:** the executor gets a base environment instead of `os.Environ()` (`internal/executor/executor.go:85`): `PATH`, the per-job `HOME`, `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT` (without them `helm` and `kubectl` do not find the cluster), and what the step sets. The agent's Vault token and settings never reach `helm`, `kubectl` or `docker compose`; otherwise a Compose file could read them through interpolation. A test with a fake `docker` that dumps its environment guards it.
- **The agent trusts its installation, not the spec.** Before it runs a job it checks:
  - `spec.TargetID` and `spec.Type` equal its own Vault identity and kind;
  - Helm: the namespace equals `SIMPLECD_AGENT_NAMESPACE`, or with `SIMPLECD_AGENT_PREVIEWS` it is a preview namespace; the chart reference passes `repoconfig.AllowedBy` with `SIMPLECD_AGENT_REGISTRIES`;
  - preview namespaces: the agent sets the labels `cd/managed` and `cd/target=<own id>` itself and tears down only namespaces that carry them. Today the executor compares against labels from the spec (`internal/executor/helm.go:97`), so a server could name the labels of a foreign namespace and have it deleted;
  - Compose: the directory guard and the Compose policy below.
- The agent buffers log and result in memory and retries `finish` for up to 10 minutes, so a short server outage loses nothing. On SIGTERM it stops acking jobs and finishes the running ones; a killed `helm upgrade` would leave the release in `pending-upgrade`. After a crash, the server fails the old run's jobs when the new run connects.
- **Capability report**, from the `target` event, so before the first deployment:
  - Vault: `sys/capabilities-self` on the target's secret path, without reading it.
  - Helm: `helm version`, `kubectl auth can-i` for the verbs the executor uses in the namespace, namespace create and delete for preview targets, and whether the target namespace enforces a Pod Security level.
  - Preview targets: Kubernetes 1.30 or newer, and the admission policy refuses a dry-run RoleBinding in the agent's own namespace.
  - Compose: `docker version`, `docker compose version`, whether the directory is writable.

### Compose policy

The agent runs `docker compose -f docker-compose.yml --env-file .env --env-file .cd.env config --format json` with `COMPOSE_EXPERIMENTAL_OCI_REMOTE=0` and `COMPOSE_EXPERIMENTAL_GIT_REMOTE=0`. Compose has then resolved includes, extends, anchors, variables and relative paths, and has fetched nothing remote. The agent checks this model, writes it to `.cd.resolved.json` with mode 0600 and runs `docker compose -f .cd.resolved.json up -d --remove-orphans`, so `.env` cannot change what runs after the check. The model contains values from `.env`, so the agent never logs it.

The check is an allowlist, because Compose keeps adding host access under new keys (`use_api_socket`, `provider`, `gpus`). An unknown key refuses the deployment, so new Compose features need a release of the agent.

| Field | Rule |
|---|---|
| top level | only `name`, `services`, `networks`, `volumes`, `secrets`, `configs`, `x-*` |
| service keys | only image, command, entrypoint, environment, container_name, depends_on, healthcheck, labels, expose, ports, restart, hostname, domainname, networks, volumes, tmpfs, secrets, configs, profiles, working_dir, user, init, read_only, cap_drop, security_opt, network_mode, extra_hosts, dns, logging, stop_grace_period, stop_signal, shm_size, ulimits, mem_limit, cpus, deploy, pull_policy, platform, tty, stdin_open, scale, `x-*`. This refuses privileged, pid, ipc, uts, userns_mode, cgroup, cap_add, devices, runtime, sysctls, volumes_from and build. |
| bind mounts | source inside `dir` after the agent resolves symlinks, no `propagation`. This covers the Docker socket and every host path. |
| named volumes | local driver, no `driver_opts` (they can bind a host path), not external |
| networks | bridge driver; `external` allowed |
| secrets and configs | `file` inside `dir` |
| `network_mode` | `none`, `bridge` or `service:<name>` |
| `security_opt` | only `no-new-privileges` |
| `deploy` | no device reservations |
| ports and labels | allowed |
| `image` | matches a prefix in `SIMPLECD_AGENT_REGISTRIES` (Docker's short names normalized, `postgres` is `docker.io/library/postgres`); an image of the deployment carries the job's digest |

- `SIMPLECD_AGENT_COMPOSE_ALLOW` lists services that skip the check, each pinned by its hash from `docker compose config --hash <service>`, for example `reverse-proxy=c00395bbd137...`. Any change to the service, including its image tag, needs a new hash. An exception for one field would be hollow: who controls the file can change the entrypoint of a service that has the Docker socket.
- Prefer to run services that need the Docker socket, such as a reverse proxy, as a separate Compose project that the VM's admin owns, joined through an external network.
- Checked against prompt's `docker-compose.prod.yml` (35 services, 14 distinct keys): the only refusal is the Docker socket of the `reverse-proxy` service (traefik).

### Executor changes

- The Vault client comes from `internal/vault` (see the Vault plan). `executor.Run` logs in on the first secret read instead of up front (`executor.go:47`); `helm.go:30,57,129` and `compose.go:32` read through one function.
- **Helm in cluster:** without a kubeconfig, `helm` and `kubectl` use the pod's service account through client-go's in-cluster fallback (check with the pinned versions). The default namespace is then the agent's own, so every call passes `--namespace`, as `helmDeploy` already does. `HELM_REGISTRY_CONFIG` still points into the job's secrets directory (`helm.go:141`), so registry logins of parallel jobs stay apart.
- **Preview namespaces as an agent:** `ensurePreviewNamespace` (`helm.go:146`) creates the namespace with all its labels in one request and never changes a namespace afterwards; `--create-namespace` is not used. It then creates the RoleBinding of its own service account to `admin` when that is missing. An existing namespace must carry the agent's labels, as today.
- **Compose local:** without SSH, the executor runs the same commands with `sh -c` and writes files locally with rename. The host check (`compose.go:20`) applies to SSH only.
- **Directory guard:** the Compose agent accepts only its own `dir`, compared by cleaned path segments after resolving symlinks. Docker access is root on the VM anyway; the guard limits mistakes, it is no sandbox.

## Installation

### Helm cluster

A second chart `simple-cd-agent`, published as an OCI chart with each release, installed once per target. The main chart is not published to a registry today, so phase 4 adds `helm package` and `helm push` to the image workflow and the release skill.

- The agent runs in its own namespace `simple-cd-agent-<target-id>` with the service account `simple-cd-agent`. The chart binds that service account to `admin` in the target namespace only. Nothing in the target namespace can then use the agent's identity: `admin` there grants token requests, impersonation and pods only for service accounts of that namespace. With the agent inside the target namespace, every deployed chart could start a pod with the agent's service account and log in to Vault as the agent.
- **Preview targets** share a cluster with other targets at AET, and a preview chart is code from a pull request that Helm applies as the agent. So a preview agent gets no cluster-wide `admin` (decided 2026-12-05):
  - **RBAC:** a ClusterRole `simple-cd-preview-agent` with namespaces `get`, `list`, `watch`, `create` and `delete`, rolebindings `create`, and `bind` on the ClusterRole `admin`. The agent creates the preview namespace with its labels in one request and then binds itself to `admin` in it. Its rights, reads included, exist only inside its own preview namespaces, so Helm's `lookup` cannot read a Secret of another namespace.
  - **A `ValidatingAdmissionPolicy` per preview agent,** in the agent chart with `previews: true`, matched on the agent's user name, `failurePolicy: Fail`: it creates namespaces only with the name `pr-*` and the labels `cd/managed=true`, `cd/target=<id>` and the Pod Security level from the chart (default `baseline`); it deletes only its own preview namespaces and changes none; every other write needs a namespace labelled `cd/target=<id>`; role bindings name only service accounts of the same namespace or the agent itself.
  - **The policy carries the security:** without it, this RBAC lets the agent bind itself to `admin` in any namespace. So the agent proves the policy at start and with every capability report, by a server-side dry run of a RoleBinding in its own namespace, and takes no preview job unless the policy refuses that.
  - Needs Kubernetes 1.30 (`ValidatingAdmissionPolicy` v1). The AET cluster runs 1.30 or newer.
  - Still open to a preview chart: the agent lists all namespaces with their labels, and preview pods reach the network like any pod. A NetworkPolicy for preview namespaces is the cluster admin's part.
  - Push preview targets keep the documented cluster-wide `admin` and the advice to use a separate preview cluster.
- Deployment with one replica (two for HA), within Pod Security `restricted`: non-root, read-only root file system, all capabilities dropped, a memory `emptyDir` for job secrets, `emptyDir` for `/tmp` and the job `HOME` directories. The service account token stays mounted for the API. A second projected token with audience `vault` and `expirationSeconds: 600` lives at `/var/run/secrets/vault/token`; the agent re-reads it at every login. `terminationGracePeriodSeconds` equals the job timeout, and the rollout uses `maxUnavailable: 0`.
- Values: `targetNamespace`, `server`, `vault.address`, `vault.auth`, `registries`, `previews`, `caFile`, `image`. The target id is no value: the agent takes it from its Vault entity.

The `target` module creates all of this. With `install = false`, or by hand, it is:

```sh
kubectl create namespace simple-cd-agent-app-test
kubectl label namespace simple-cd-agent-app-test pod-security.kubernetes.io/enforce=restricted
kubectl create namespace app
kubectl label namespace app pod-security.kubernetes.io/enforce=baseline \
  pod-security.kubernetes.io/warn=restricted pod-security.kubernetes.io/audit=restricted
helm upgrade --install simple-cd-agent oci://ghcr.io/mtze/charts/simple-cd-agent --version 0.2.0 \
  --namespace simple-cd-agent-app-test --set targetNamespace=app \
  --set server=https://cd.example.org --set vault.address=https://vault.example.org \
  --set vault.auth=jwt:simple-cd-jwt-aet-dev/app-test --set 'registries={ghcr.io/example}'
```

`baseline` is the default for target namespaces because many application charts fail `restricted`; use `restricted` where the chart allows it. No secret at all at the target.

### Compose VM

The container runs as root: Docker socket access is root on the VM anyway, and root avoids mapping the socket's group, the directory's owner and read rights on `/root/.docker/config.json`.
The target directory is mounted at the same path, so relative bind mounts in Compose files resolve to the same host paths.

```sh
install -d -m 0750 /opt/simple-cd/prompt-dev
install -m 0600 /dev/null /etc/simple-cd-agent-prompt-dev.approle   # role_id from the module's output, secret_id from the command below
docker run -d --name simple-cd-agent-prompt-dev --restart unless-stopped \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /opt/simple-cd/prompt-dev:/opt/simple-cd/prompt-dev \
  -v /etc/simple-cd-agent-prompt-dev.approle:/run/approle:ro \
  -v /root/.docker/config.json:/root/.docker/config.json:ro \
  -e SIMPLECD_AGENT_SERVER=https://cd.example.org -e VAULT_ADDR=https://vault.example.org \
  -e SIMPLECD_AGENT_VAULT_AUTH=approle:simple-cd-approle:/run/approle \
  -e SIMPLECD_AGENT_REGISTRIES=ghcr.io/prompt-edu/prompt,docker.io/library/postgres,docker.io/library/nginx \
  ghcr.io/mtze/simple-cd-executor:0.2.0 agent
```

- The secret-id comes from `vault write -f -field=secret_id auth/simple-cd-approle/role/prompt-dev/secret-id`, run by an admin; Terraform issues none, see [the Vault plan](vault-secrets.md#what-stays-outside-terraform). Add `-wrap-ttl=10m` when it travels through a chat or a ticket.
- The secret-id does not expire (decided 2026-12-05): whoever reads the file is root on the VM and controls the target anyway, and an expiry would stop the agent when someone forgets to rotate. To rotate, issue a new one, let the Ansible role write it and destroy the old one; Vault's audit log shows every login.
- **Several targets on one VM** run one agent container each. They do not protect each other: every container with the Docker socket is root on the VM and can read the other agents' AppRole files. The docs say so; put targets that need isolation on separate VMs.
- The Docker config mount carries registry logins for private images, inline (no credential helpers in the image). Without private images, leave it out. `shortcut: pull credentials stay in the VM's Docker config, read them from the target's Vault path when someone needs them rotated centrally.`
- This exact snippet, as the module's `vm_setup` output prints it, is part of the end-to-end test.
- **Ansible role `compose_agent`** (collection `mtze.simple_cd` in `ansible/`, only `ansible.builtin` modules): installs Docker when `docker compose version` does not work yet, creates the directory and the AppRole file (`role_id` and `secret_id` as variables, written with `no_log`), and keeps the agent container at the wanted version. One playbook run updates the agents of all VMs. The rest of the paused collection (`deploy_user`, `ansible_host`) stays paused: agents need no deploy user.

### Image

No new image: the existing `simple-cd-executor` image gets the Docker CLI and the Compose plugin and runs the agent with the `agent` argument.

### What admins still do

On one docs page:

- `admin` covers namespaced objects only; charts with CRDs or cluster-scoped objects need more.
- Image pull secrets in the namespace (Helm), or the Docker config on the VM (Compose).
- Outbound HTTPS from the agent to the server, Vault and the registries; the private CA if there is one.
- The Gateway allows streams of an hour. To keep the UI internal while agents connect over the internet, a second `HTTPRoute` for the path prefix `/agent/v1` on a public host name, no code.

## UI and API

- `GET /api/admin/agents`: per target the runs with version, host name, last seen and capability report, plus agents that are connected but not configured. Admin > Agents shows it with one row per agent target: configuration loaded, agent connected, capability checks.
- The target view gets `agent: {online, lastSeen, version, ready}` and `state` (the last install report with drift). The target card shows online, health and drift; the deploy dialog warns when the agent is offline or a check failed.
- `docs/reference/api.md` and `web/src/api/types.ts` in the same change. MCP target views get the same fields, so a coding agent sees drift and health too.

## Security

- New invariants for `AGENTS.md` and the `security-invariants` skill:
  - `/agent/v1/` takes only Vault identity tokens of the agent role, never cookies or Keycloak tokens; an agent sees and reports only jobs and state of its own target, with the claim id of its run.
  - The agent passes no part of its own environment to deployment tools.
  - State reports carry only allowlisted fields, never values, environment variables, labels or annotations.
  - The agent checks every job against its own installation: target, kind, namespace or directory, registry prefixes, and for previews labels it set itself.
- The CSRF invariant names `/agent/v1/` as an exception next to `/mcp`.
- Unchanged: provenance from GitHub, the registry allowlist on the server, the server never reads deployment secrets, roles checked on the server before a job exists.
- **A stolen identity token** (15 minutes) or a stolen AppRole file: the attacker reads that target's specs (no secrets) and its Vault secret, can claim jobs to block them, and can report a false success or false state, which sets the target's current artifact and the GitHub deployment status. They cannot start a deployment or reach other targets. `security.md` says this.
- **A compromised server** never receives an agent target's secrets: they do not pass through it, and its Vault policy does not cover them. It still chooses the chart, the values and `helm.set` (or the Compose file), and the agent merges the target's secrets into them, so a chosen chart or value can send the secrets elsewhere. The agent checks the chart reference (Helm) and every image (Compose) against its own registry list from installation; Helm values stay free-form, so this check does not stop a misused allowed chart or a host set in the values. The namespace RoleBinding (Helm) and the Compose policy limit where a spec lands; stage 2 (attestations) removes the server's choice.
- **Whoever applies the Terraform** holds admin rights on simple-cd's objects in Vault, on the target clusters and on the configuration at once. The state holds no secret values and no secret-ids. Protect the state and the pipeline like the configuration repository.
- **One agent per target** means a compromised agent reaches one namespace or one directory. On a VM with several agents this does not hold, see above.
- **Isolation per deployment:** jobs of one agent (several previews at once) share one pod. They belong to one target; secrets, `HOME` and registry logins stay per job.

### Hardening against a compromised server (stage 1)

Decided on 2026-12-05. Each item limits what a compromised server can do without trusting the server:

| Measure | Where | Effect |
|---|---|---|
| Push needs a permission: `defaults.push` (default `false`) or `projects.<owner/repo>.push: true`. Without it, a target with `push: true` and every Ansible target, which is always push, is a validation error | `internal/config` | production targets run through agents, so no Job the server starts can reach their secrets |
| Pod Security Admission on every target namespace: `baseline` enforced, `restricted` as warning; `restricted` enforced on the agent's own namespace | `target` module, capability report, docs | a manipulated chart gets no privileged pods and no `hostPath` |
| The agent in its own namespace | agent chart | a deployed chart cannot take the agent's Vault identity |
| Preview agents without cluster-wide `admin`, held to their own preview namespaces by RBAC and a ValidatingAdmissionPolicy | agent chart, executor | a chart from a pull request cannot read other namespaces' Secrets, write outside its namespace or take the agent's identity |
| Registry check in the agent with `SIMPLECD_AGENT_REGISTRIES` from installation: the chart reference (Helm), every image (Compose) | target agent | a compromised server cannot deploy a chart or Compose image from a foreign registry |
| Compose policy in the agent: an allowlist of keys on the resolved model from `docker compose config`, bind mounts inside `dir`, and the agent runs exactly the checked file; exceptions pin a whole service by its config hash | target agent, before `docker compose up` | a Compose file from the server or the repository cannot become root on the VM |
| Freeze switch in Vault: `secret/simple-cd/_freeze` for all targets, `secret/simple-cd/targets/<id>/_freeze` for one; agents and executor Jobs read both before each job and refuse while one exists. Only a 404 with an empty `errors` list counts as no freeze; a 404 from a missing mount or a wrong path, and every other error, refuses, so a wrong mount setting cannot switch the freeze off | agent, executor, Vault policies | admins stop deployments without the server |
| Traces outside the server: Vault audit device (docs), every job in the agent's own log, every audit event also as a JSON line on the server's stdout | docs, agent, `store.Audit` | a compromised server cannot erase what happened |
| NetworkPolicy for the server pod, egress only to Postgres, Keycloak, GitHub, Vault and the allowed registries | chart (`networkPolicy.enabled`, egress CIDRs as values) | harder to carry data off |
| Install the GitHub App only on the repositories of configured projects | docs | the App key reads less private code |

Stage 2 (the agent verifies a GitHub attestation of `deploy.json` and a local source policy) is postponed; it would make the server unable to deploy anything but genuine builds.

## Phases

Each phase is one pull request with tests and docs. The order across both plans (decided 2026-12-05): the Vault plan's phase 1 (layout, per-reader policies, `push: true`), then phases 1 to 4 here with the Vault plan's phase 2, which is the first milestone: prompt-dev deploys through the Compose agent. Then phases 5 to 7, and last the Vault plan's phase 3 (the server's own secrets).

1. **Config and protocol types:** `agent`, `push`, `defaults.push`, the `dir` default, validation, `internal/agentapi`, ADR 0015 accepted, terminology table. Validation still refuses `agent: true` with "target agents arrive in the next release", so no target reaches `BuildSpec` half done.
2. **Server:** migration, identity token check, `runner.Agent`, `runner.Switch`, agent-only servers, SSE stream, dispatch, `/agent/v1/` handlers, reports, audit to stdout. Tests with `httptest`, a fake Vault JWKS and the dev Postgres: two server replicas and two agent runs racing for one job, a lost notify, a lost ack, an ack racing a re-claim, a lost agent, a restarted agent with the same host name, a cancel while the stream is down, a late finish, a server restart during a job, an unconfigured agent, a removed target, an expired identity token, log retries. `core`: deploy, auto-deploy and preview teardown with the agent offline.
3. **Target agent and executor:** `agent` command, Vault login (JWT and AppRole), freeze switches, explicit child environment, the checks of every job against the installation, Helm in cluster, Compose local, Compose policy, preview namespaces with their own RoleBinding, capability report, install state with the field allowlist, retries, graceful stop. A Compose test runs the policy against a file with every known bypass (include, extends, anchors, interpolation, volume driver options). Tests against an `httptest` server and Vault with fake `helm`, `kubectl` and `docker` on `PATH`.
4. **Packaging and first end-to-end:** Docker CLI in the executor image, the `simple-cd-agent` chart with `helm lint`, OCI publishing in the image workflow and the release skill, the preview RBAC and admission policy in that chart, the `target` Terraform module, the Ansible role `compose_agent` with a CI job that runs it twice against the runner (the second run changes nothing); then at once a Helm agent in the kind e2e with one target, installed by the module, a preview agent whose chart with `lookup` on a foreign Secret and whose RoleBinding in the agent's namespace both fail, and the Compose snippet against the CI runner's own Docker socket with a same-path directory.
5. **UI and API:** Admin > Agents, target state and drift, deploy dialog warning, MCP fields.
6. **Docs and hardening:** admin pages lead with Terraform and target agents, push becomes "Without a target agent", "What admins still do", NetworkPolicy in the chart, `security.md`, `AGENTS.md`, diagrams (component, deployment and the deploy sequence), `CHANGELOG.md`.
7. **AET:** prompt-dev and the dev cluster targets through Terraform, next to the Rancher projects. prompt's `reverse-proxy` (traefik) mounts the Docker socket, which the Compose policy refuses. Decided (2026-12-05): it moves into a Compose project of its own that the VM's admin owns and simple-cd never deploys; the network is already external. No hash exception.
8. **Setup assistant, only if still wanted:** see [Checking a new target](#checking-a-new-target).

Phases 2 and 3 run in parallel once phase 1 fixed config, spec and protocol types.

## Review

A review against the code (2026-12-05) found the token leak through the child environment, that `runner.Process` cannot be reused, that a server restart would fail running agent jobs, the clock mismatch between enqueue and claim, the missing agent-only server, the broken `docker run` snippet, the log storage, the lost-ack and versioning gaps and a capability report that came too late. All are worked in. Cut on its advice: a rate limit on the agent endpoint and a banner for agents without targets.

After the review the user decided: SSE and HTTP instead of gRPC, install state reports, all secrets and identities in Vault, stage 1 of the hardening, one agent per target and the setup assistant.

A second review (2026-12-05) checked those parts against the code, with one investigation each for Vault, the Compose policy, the protocol and the Kubernetes side. It found and fixed:

- The claim that a compromised server cannot read agent targets' secrets was too strong: the server picks the chart and values the secrets are used with. Reworded, and the agent now checks registries itself.
- The agent inside the target namespace let every deployed chart take the agent's Vault identity. It now runs in its own namespace.
- Preview teardown trusted labels from the spec; a server could have had a foreign namespace deleted.
- The Compose policy checked the raw file and was a deny list. It now checks the resolved model with an allowlist and runs exactly the checked file.
- Dispatch relied on a best-effort notify; a restarted agent with the same host name hid its dead job; a cancel could be missed; free slots were only sent once. See Protocol.
- Deploys to an offline agent would have held slot and lock and abandoned previews. They are refused or wait now. The user confirmed the refusal with `409` (2026-12-05).
- `helm status -o json` carries the values; the report uses `helm history`. Drift compares configured image strings, not `imageID`.
- The explicit child environment would have hidden the cluster from `helm` and `kubectl`.

The Vault mechanics were tested on a throwaway Vault 2.0.4 (OSS, the version AET runs) and 2.2.2: entity metadata in policy templates, JWT auth with static keys, identity tokens without touching the shared issuer setting, the freeze paths and their status codes, `sys/capabilities-self`. Kubernetes auth comes from the plugin's source and docs, not from a test.

After the second review the user decided (2026-12-05): setup through Terraform modules instead of a shell script and printed `vault` commands, because AET already manages Vault and Rancher projects with Terraform. A prototype of both modules passed against Vault 2.0.4, see [the Vault plan](vault-secrets.md#tests); it showed that Terraform must not issue the AppRole secret-id. The Kubernetes and Helm resources of the `target` module are untested.

In the grilling (2026-12-05) the user decided: Vault stays a hard prerequisite, also for the server's own secrets, and the local stack is the way to try simple-cd; the setup assistant moves to the end and shrinks, because Terraform replaced its commands and Admin > Agents shows the live status. Both targets reach the server directly, without a proxy. The admin updates agents through Terraform and, on VMs, the Ansible role `compose_agent`, which is part of phase 4. During a Vault outage simple-cd stands still and says why, see [the Vault plan](vault-secrets.md#when-vault-is-down).

Previews share a cluster with other targets at AET, so the preview agent lost its cluster-wide `admin`. A prototype of the RBAC and the admission policy passed in kind on Kubernetes 1.37 with a real service account token: a preview deploy, upgrade, uninstall and teardown work; a pod or RoleBinding in the agent's namespace, a token request for the agent, `lookup` on a foreign Secret, writes and deletes in foreign namespaces, a binding to `cluster-admin`, and removing the policy all fail. Untested: the per-agent policy with a fixed id (the prototype used one shared policy that reads the id from the user name), the dry-run self-check, and Kubernetes 1.30. The kind e2e covers the first two.

Before building, check on the real tools: the pinned `helm` and `kubectl` fall back to the pod's service account; `helm history -o json` has the fields above; `docker compose up` on the resolved model behaves like on the original file.

## Open questions

1. Answered: the prompt-dev VM and the AET cluster both reach Vault. The other Vault questions are in [the Vault plan](vault-secrets.md#open-questions).
2. Should the Compose agent also come as a plain binary with a systemd unit? Recommendation: not now.

## Verification (2026-12-05)

- Unit and database tests for every package, UI tests, chart lint and Terraform validate pass.
- The end-to-end test in kind sets up Vault and two target agents with the Terraform modules and passes: a push target with secrets from Vault, a Helm target agent with its reported revision and no drift, a deployment through MCP, and a preview through the preview target agent up to its teardown.
- The same test passed in the shared Rancher RKE2 1.35 student cluster with an own Vault OSS 2.0.4, Terraform with the cluster's service account keys as JWT keys, and nodes pulling from a test registry.
- A hand-changed image in the target namespace showed up as drift on the target.
- A Compose target agent, started with `docker run` and AppRole like the Ansible role starts it, deployed a Compose project through the policy check and reported its container. The kind end-to-end test now runs this in CI, against a Docker-in-Docker daemon on the kind network.
- The kind end-to-end test starts the server with its secrets from Vault, and Vault reviews logins as a Vault outside the cluster would. Without the chart's `vault.tokenReview` binding the server refuses to start with `403 permission denied` from Vault.
- Rerun in the student cluster after the server moved its secrets to Vault: the server read them from the cluster's own test Vault, the push target, the Helm target agent, MCP and the preview passed, and a hand-changed image showed up as drift. The Compose target agent ran in kind only, since the shared cluster takes only objects with the test prefix.
- Token review against a real cluster: a Vault outside the student cluster, set up with `deploy/terraform/vault` and the cluster's CA, refused a service account token of the student cluster with `permission denied`; with the binding that `vault.tokenReview` renders, the login worked and `sys/capabilities-self` showed `deny` on `targets/x` and `read` on `server`.

Fixes the cluster tests found:

- On Rancher the preview target agent needs `updatepsa` on `projects.management.cattle.io`, or Rancher's webhook refuses its Pod Security labels.
- Executor Jobs run in their own namespace, so `vault.address` needs a full service name.
- The target agent accepted only 200 for an ack; the server answers 204.
- The target agent ignored `SIMPLECD_REGISTRY_PLAIN_HTTP`, which test setups with a plain-http registry need.
