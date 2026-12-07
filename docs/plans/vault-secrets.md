---
title: "Plan: secrets only in Vault"
nav_exclude: true
---

# Plan: secrets only in Vault

Implements [ADR 0016](../adr/0016-secrets-only-in-vault-with-policy-per-reader.md).
Status: draft (2026-12-05), nothing built. Target agents build on it, see [the agent plan](target-agent.md). Setup runs through Terraform modules ([ADR 0017](../adr/0017-setup-with-terraform-modules.md)).

## Goal

- Every secret simple-cd uses or manages lives in Vault, protected by a policy that covers only its reader.
- A team that wants to run simple-cd applies one Terraform module to its Vault and then only writes secrets.

## Layout

KV v2, mount `secret` and prefix `simple-cd` by default (`SIMPLECD_VAULT_KV_MOUNT`, `SIMPLECD_VAULT_PREFIX`, chart `vault.kvMount`, `vault.prefix`).

| Path | Keys |
|---|---|
| `secret/simple-cd/server` | `database_url`, `oidc_client_secret`, `github_private_key`, `github_webhook_secret`, `registry_auth` (optional, Docker `config.json`) |
| `secret/simple-cd/targets/<target-id>` | Helm: `values`, `registry_username`, `registry_password`, and `kubeconfig` for push targets. Compose push targets: `ssh_private_key`, `ssh_known_hosts`, `ssh_user`. Ansible: the same SSH keys. Read by the target's executor Job or its target agent, one target being either. |
| `secret/simple-cd/_freeze`, `secret/simple-cd/targets/<target-id>/_freeze` | `reason`; while one exists, agents and executor Jobs refuse to deploy (see the agent plan). |

One secret per target instead of one per kind keeps the admin's work to one `vault kv put` per target and gives the policy exactly one path.
Missing optional keys are fine; missing required keys fail with a message that names the key, as today.

## Policies

Shipped as files in `deploy/terraform/vault/policies/`; the Terraform module fills in the KV mount, the prefix and the accessor:

```hcl
# simple-cd-server
path "secret/data/simple-cd/server" { capabilities = ["read"] }

# simple-cd-executor (template; <k8s> is the accessor of the Kubernetes auth mount)
path "secret/data/simple-cd/targets/{{identity.entity.aliases.<k8s>.metadata.service_account_name}}" { capabilities = ["read"] }
path "secret/data/simple-cd/targets/{{identity.entity.aliases.<k8s>.metadata.service_account_name}}/_freeze" { capabilities = ["read"] }
path "secret/data/simple-cd/_freeze" { capabilities = ["read"] }

# simple-cd-agent (template)
path "secret/data/simple-cd/targets/{{identity.entity.metadata.target}}" { capabilities = ["read"] }
path "secret/data/simple-cd/targets/{{identity.entity.metadata.target}}/_freeze" { capabilities = ["read"] }
path "secret/data/simple-cd/_freeze" { capabilities = ["read"] }
path "identity/oidc/token/simple-cd-agent" { capabilities = ["read"] }

# simple-cd-admin, for people and CI that maintain the secrets
path "secret/data/simple-cd/*"     { capabilities = ["create", "update", "read", "delete"] }
path "secret/metadata/simple-cd/*" { capabilities = ["list", "read", "delete"] }
```

No reader gets `list`: a reader knows its path and never needs to see others.

## Identities

### Server

- Kubernetes auth on the mount `simple-cd-kubernetes`, which the Terraform module creates (`SIMPLECD_VAULT_AUTH_MOUNT`, chart `vault.authMount`), role `simple-cd-server`, bound to the server's service account and namespace, policy `simple-cd-server`.
- The server reads `secret/simple-cd/server` at start, before it opens the database. A changed secret takes effect at the next restart.
  `shortcut: no live reload of the server's own secrets, re-read on a timer when rotation without restart is needed.`
- **Self-check at start:** `sys/capabilities-self` on `secret/data/simple-cd/targets/x` and on the path of every configured target (a glob policy such as `targets/app-*` would pass a check of `x` alone). Unless every answer is exactly `deny`, the server logs why and refuses to start. A root token answers `root` and is refused too. A too-broad policy is a configuration error, not a warning.
- The Vault client moves from `internal/executor/vault.go` into a shared package `internal/vault` (login, KV read, capabilities), still plain HTTP.

### Executor Jobs (targets without an agent)

- Jobs run in their own namespace, `simple-cd-executors` by default (the runner already supports `SIMPLECD_JOB_NAMESPACE`).
- The chart creates one service account per target from `values.config`, named like the target id, in that namespace, without Kubernetes rights. The server's Role there may create Jobs and read their pods and logs.
- Kubernetes auth role `simple-cd-executor`: `bound_service_account_names=*`, `bound_service_account_namespaces=simple-cd-executors`, policy `simple-cd-executor`. Each service account can only reach the path with its own name. The policy template uses the mount's accessor, not its path; the module reads it from the mount it creates, so the policy follows when the mount is created anew.
- Kubernetes auth needs Vault to reach the TokenReview API of the cluster that runs simple-cd, as today. A Vault outside that cluster reviews each login with the logging-in token, so the chart value `vault.tokenReview` binds `system:auth-delegator` to the server's and the executor service accounts; the kind e2e runs this way.
- The runner sets `serviceAccountName` to the target id instead of `simple-cd-executor`.
- Validation refuses the target id `default`, because the namespace's `default` service account would otherwise read that target's secrets.
- A target added to the configuration outside the chart (a ConfigMap managed elsewhere) needs its service account; the worker fails such a deployment with "service account <id> is missing in simple-cd-executors".

### Target agents

See [the agent plan](target-agent.md#identity-and-vault). In short: one agent per target, a Vault entity per agent with the metadata `target=<target-id>`, an auth method alias per agent (JWT for clusters, AppRole for VMs), the `simple-cd-agent` policy, and a Vault identity token that the agent shows to the server. Agent and executor Job of a target read the same path, so switching a target between push and agent moves no secrets (the push-only keys `kubeconfig` and `ssh_*` can then be deleted).

## When Vault is down

Decided 2026-12-05: simple-cd stands still and says why. Nothing is cached outside Vault.

| Part | Behaviour |
|---|---|
| Running server | keeps working; its secrets are in memory |
| Server start | exits with a message that names Vault; Kubernetes restarts it until Vault answers. No retry loop of its own |
| Target agents | finish running jobs, retry the login with backoff; after at most 15 minutes the identity token expires, the agent counts as offline and deploys get `409` |
| Push deployments | the Job fails at its first secret read with Vault's error, as today |
| Auto-deploys, preview teardowns | wait and catch up, like for any offline agent |

- The server asks `sys/health` every 30 seconds. While Vault does not answer, the admin banner says "Vault unreachable since ...", and the `409` for an offline agent adds that as the likely reason.
- Longer-lived agent tokens or a copy of the server's secrets in a Kubernetes Secret would soften this, and both are refused: the first keeps a revoked agent working longer, the second puts secrets outside Vault.

## Terraform modules

Setup runs through two Terraform modules in `deploy/terraform/` ([ADR 0017](../adr/0017-setup-with-terraform-modules.md)).
They use the `hashicorp/vault`, `hashicorp/kubernetes` and `hashicorp/helm` providers; simple-cd gets no provider of its own.

### `vault`, once per Vault

Creates, all with the prefix `simple-cd`:

- the four policies;
- the Kubernetes auth mount `simple-cd-kubernetes` for the cluster that runs simple-cd (`kubernetes_host`, `kubernetes_ca_cert`; a Vault outside that cluster cannot fall back on a local CA), with the roles `simple-cd-server` and `simple-cd-executor`;
- the AppRole mount `simple-cd-approle` for Compose agents;
- one JWT auth mount `simple-cd-jwt-<cluster>` per entry of `clusters`, with the cluster's signing keys as PEM or its `jwks_url`;
- the OIDC key `simple-cd` with `allowed_client_ids=simple-cd-server` and the role `simple-cd-agent` with `client_id=simple-cd-server`, `ttl=15m` and the claim template for the target.

It never writes `identity/oidc/config`: the issuer there applies to every role on the Vault and would break other teams' verifiers. Tokens carry Vault's `api_addr` as issuer.
It does not create the KV mount; `kv_mount` names an existing one.
Its outputs (mount paths, accessors, the agent policy) go into the `target` module and the chart values `vault.*`.

### `target`, once per target

See [the agent plan](target-agent.md#terraform). For a target with an agent it creates the entity, the alias and the JWT role or AppRole, installs the agent in a Helm cluster and returns the target's configuration entry.
Removing the module block removes all of it, and a running agent token loses access at once, because the policy template no longer resolves.

### What stays outside Terraform

- **Secret values:** `vault kv put secret/simple-cd/targets/<id> ...`, by people with the `simple-cd-admin` policy. Terraform would keep them in its state.
- **The AppRole secret-id of a Compose agent:** `vault write -f -field=secret_id auth/simple-cd-approle/role/<id>/secret-id`, once per VM and again to rotate. Terraform would either keep it in its state or, wrapped, issue a new one on every apply after the first use.
- **A cluster's signing keys:** Terraform cannot turn a JWKS into PEM. `simple-cd vault jwt-config <cluster>` reads the JWKS on stdin (`kubectl get --raw /openid/v1/jwks`) and prints the PEM keys for the `clusters` variable. Where Vault reaches the cluster, `jwks_url` needs no keys.

**Who applies:** platform admins only (decided 2026-12-05). A project team opens a pull request with its module block against the Terraform repository; an admin reviews and applies it. There is no narrower Vault policy for Terraform: Vault's entity endpoints work on ids, so a policy cannot limit them to simple-cd's entities. `docs/admin/terraform.md` lists every Vault path the modules write.

Teams without a Terraform setup apply the modules from a laptop with local state. There is no second way through shell scripts, so there is one thing to test and document.
The policy files stay plain HCL, so a reader sees what each identity may do without knowing Terraform.

## Configuration changes

**Breaking**, in the target configuration:

| Before | After |
|---|---|
| `cluster: vault:secret/cd/clusters/test` | `push: true`; the kubeconfig is the key `kubeconfig` of the target's secret |
| `values: vault:...` | key `values`; inline `values` stay |
| `registryCredentials: vault:...` | keys `registry_username`, `registry_password` |
| `ssh: vault:...` (Compose) | `push: true` with `host`; keys `ssh_*` |
| `ansible.credentials: vault:...` | keys `ssh_*` |

Helm and Compose targets set either `agent` or `push: true`; neither is a validation error that recommends `agent`.
`simple-cd validate` reports every old field with the new key. There is no migration script: no installation holds real secrets in the old layout yet (AET never had a connected Vault), so the changelog entry is enough.

## Docs

- `docs/admin/vault.md` rewritten around the layout, the policies and the modules; a new `docs/admin/terraform.md` with a complete example next to Rancher projects.
- `docs/admin/installation.md`: the chart has no `existingSecret` any more; `vault.*` values.
- `docs/admin/security.md`: the known limit about the shared role goes, the limit about the server picking Job identities is new.
- `docs/admin/configuration.md`, `docs/reference/environment.md`, `CHANGELOG.md` with **Breaking:**, a migration section.
- The `security-invariants` skill: the server's policy reads only its own path, and every reader has exactly one path.

## Tests

- `internal/vault` against an `httptest` Vault, including the capabilities check.
- The e2e run in kind applies the Terraform modules instead of its own Vault commands, so the modules are tested in CI. Terraform runs from the `hashicorp/terraform` image, so nobody installs it. CI also runs `terraform fmt -check` and `terraform validate`. A second target checks that its Job cannot read the first target's secret (the executor reports `403` and fails).
- The local stack (`make dev-up`) gets a Vault dev container; `make dev-seed` applies the `vault` module the same way and writes the server's and the targets' secrets, so development uses the same paths.
- A prototype of both modules ran against a throwaway Vault 2.0.4 with Terraform 1.17 (2026-12-05): a Helm agent and a Compose agent each read only their own target and get an identity token with their target; a second plan shows no changes once the PEM keys go through `trimspace`; removing a target cuts a running agent token off; `terraform destroy` leaves nothing named `simple-cd`. Not covered: a Kubernetes auth login, and the Kubernetes and Helm resources of the `target` module.

## Phases

1. `internal/vault`, layout, per-target service accounts, policy templates, `push: true`, removal of `vault:` references, the `vault` Terraform module, e2e. Independent of the agent and useful at once on AET, which has Vault.
2. With the agent: JWT and AppRole mounts, identity tokens, the `target` Terraform module.
3. Server secrets from Vault, chart without Secret, self-check, the `sys/health` banner. Last, after the agent runs at AET (decided 2026-12-05): it blocks nobody today and changes the chart for every installation. Built on 2026-12-05 together with phases 1 and 2; the kind e2e reads the server's secrets from Vault.

## Open questions

1. Answered: Vault OSS 2.0.4, so no Enterprise namespaces. Everything here except Kubernetes auth passes on a throwaway Vault 2.0.4 and 2.2.2.
2. Answered: the prompt-dev VM and the AET cluster both reach Vault, so target agents work on both.
3. Answered: both. Terraform modules are the setup path; the CLI stays for secret values and AppRole secret-ids.
4. Answered: simple-cd uses `secret/simple-cd/` in the existing KV mount. Mount and prefix stay variables for other installations.
5. Answered from the Kubernetes auth plugin's source: `bound_service_account_names=*` with a fixed namespace is valid, and the alias always carries `service_account_name`. Checked with a Vault outside the student cluster: it reaches the TokenReview API with the `vault.tokenReview` binding (docs/plans/target-agent.md, verification). Still to check on our Vault in the rollout: that its network reaches that API.
