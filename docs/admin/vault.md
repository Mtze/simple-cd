---
title: Vault
parent: Administrators
nav_order: 4
---

# Vault setup
{: .no_toc }

Every secret a deployment needs lives in Vault: secret Helm values, registry logins, and for push targets kubeconfigs and SSH keys.
The server never reads them.
Each target has one secret, and only that target's reader can read it: its [target agent](target-agents.md), or for a push target its executor Job.

1. TOC
{:toc}

## Set it up with Terraform

The Terraform module [`vault`](terraform.md#module-vault) creates everything on this page except the KV mount and the secret values.
Apply it once per Vault.
All names it creates start with `simple-cd`, and it never changes Vault-wide settings such as the identity token issuer.

## Layout

simple-cd reads KV version 2 secrets below one prefix of an existing mount, `secret` and `simple-cd` by default (chart `vault.kvMount` and `vault.prefix`, settings `SIMPLECD_VAULT_KV_MOUNT` and `SIMPLECD_VAULT_PREFIX`):

| Path | Content | Reader |
|---|---|---|
| `secret/simple-cd/targets/<target id>` | the target's secrets, keys below | the target's target agent or executor Jobs |
| `secret/simple-cd/_freeze` | `reason`; stops every deployment while it exists | every target agent and executor Job |
| `secret/simple-cd/targets/<target id>/_freeze` | `reason`; stops this target's deployments | the target's reader |
| `secret/simple-cd/server` | the server's own secrets, see [server secrets](installation.md#server-secrets) | the server |

The target configuration names no paths: the path follows from the target id.
Switching a target between `agent: true` and `push: true` moves no secrets.

## Keys of a target secret

All values are strings, and every key is optional until a deployment needs it.
A missing required key fails the deployment with a message that names the key, never a value.

| Key | Used by | Content |
|---|---|---|
| `values` | Helm | a YAML document, merged over the target's inline values and below `helm.set` |
| `registry_username`, `registry_password` | Helm | login for the chart registry (`helm registry login`) |
| `kubeconfig` | Helm push targets | a complete kubeconfig, see [target clusters](target-clusters.md#build-the-kubeconfig) |
| `ssh_private_key`, `ssh_known_hosts`, `ssh_user` | Compose push and Ansible targets | SSH key, `known_hosts` (required for Compose and for SSH git URLs, no trust on first use) and user (Compose default `deploy`) |

```sh
# Helm target with a target agent: secret values and a private chart registry
vault kv put secret/simple-cd/targets/app-test values=@values-app-test.yaml \
  registry_username=cd-bot registry_password=@ghcr-token.txt

# Compose push target
ssh-keyscan -t ed25519 vm1.example.org > known_hosts   # verify the fingerprint out of band
vault kv put secret/simple-cd/targets/app-prod ssh_private_key=@id_ed25519 ssh_known_hosts=@known_hosts ssh_user=deploy
```

`vault kv put` replaces every key of a secret; use `vault kv patch` to add or change one key.
Secret values stay outside Terraform, because Terraform would keep them in its state.
Write them as a person or CI with the policy `simple-cd-admin`.

## Policies

Each reader gets a policy that covers only its own path.
No reader gets `list`.
The module ships them as plain HCL in `deploy/terraform/vault/policies/`:

| Policy | Allows |
|---|---|
| `simple-cd-executor` | read `targets/<service account name>`, its `_freeze` and the global `_freeze`. A template turns the Job's service account name into the path |
| `simple-cd-agent` | read `targets/<target>`, its `_freeze`, the global `_freeze`, and `identity/oidc/token/simple-cd-agent`. A template takes `<target>` from the metadata `target` of the target agent's Vault entity; an entity without it reads nothing |
| `simple-cd-server` | read `server` |
| `simple-cd-admin` | create, update, read and delete below the prefix, for people and CI that maintain the secrets |

## Identities

| Reader | Auth mount | Role | Who may log in |
|---|---|---|---|
| executor Jobs | Kubernetes `simple-cd-kubernetes` | `simple-cd-executor` | every service account in `simple-cd-executors`; the chart creates one per push target, named like it |
| Helm target agent | JWT `simple-cd-jwt-<cluster>` | `<target id>` | the service account `simple-cd-agent` in `simple-cd-agent-<target id>`, with a projected token of audience `vault` |
| Compose target agent | AppRole `simple-cd-approle` | `<target id>` | whoever holds the role-id and secret-id file on the VM |
| server | Kubernetes `simple-cd-kubernetes` | `simple-cd-server` | the server's service account, at start |

- Executor Jobs run in `simple-cd-executors`, not in the server's namespace. The chart's `vault.address` must resolve from there: use a full service name such as `http://vault.vault.svc:8200` for an in-cluster Vault, not a short name.
- Each target agent is a Vault entity `simple-cd-agent-<target id>` with the metadata `target=<target id>` and one alias. The [`target` module](terraform.md#module-target) creates it.
- **Kubernetes auth** needs Vault to reach the TokenReview API of the cluster that runs simple-cd. The module sets `kubernetes_host` and `kubernetes_ca_cert`. A Vault outside that cluster then reviews each login with the logging-in token itself, so those service accounts need the ClusterRole `system:auth-delegator`: set the chart value `vault.tokenReview: true`, which binds it to the server's service account and to each executor service account. The end-to-end test runs this way.
- **JWT auth** checks a cluster's service account tokens against its public signing keys, so Vault needs no access to that cluster. Give the module either `jwks_url` (Vault fetches the keys) or `pubkeys` as PEM. When the cluster rotates its key, add the new key while the cluster publishes both, and apply.
- **AppRole secret-ids** stay outside Terraform. Issue one per VM, and again to rotate:

  ```sh
  vault write -f -field=secret_id auth/simple-cd-approle/role/prompt-dev/secret-id
  ```

  Add `-wrap-ttl=10m` when it travels through a chat or a ticket. Secret-ids do not expire; destroy the old one after a rotation.

## Identity tokens

A target agent proves who it is to the server with a Vault identity token, not with a token from simple-cd:

- The module creates the OIDC key `simple-cd` and the role `simple-cd-agent` with `client_id=simple-cd-server`, a lifetime of 15 minutes and the claim `simple_cd_target` from the entity metadata.
- The server loads the public keys from `VAULT_ADDR`. It needs no Vault token and no policy for that.
- Tokens carry Vault's `api_addr` as issuer. The server reads it from Vault's discovery document, so its own address for Vault may differ.
- Disable the entity or its alias, or remove the target's module block, to revoke a target agent. Its current token expires within 15 minutes.

## Freeze switches

Platform admins stop deployments without the server:

```sh
vault kv put secret/simple-cd/_freeze reason="incident 4711"          # all targets
vault kv put secret/simple-cd/targets/app-prod/_freeze reason="audit" # one target
vault kv metadata delete secret/simple-cd/_freeze                     # lift it
```

Every target agent and executor Job reads both paths before each job and refuses while one exists.
Only a plain "not found" counts as no freeze; any other error refuses, so a wrong mount setting cannot switch the freeze off.
Admin > Agents shows the freeze in the check "vault: read the freeze switches".

## When Vault is down

simple-cd stands still and says why; nothing is cached outside Vault.

- The server asks `sys/health` every 30 seconds. While Vault does not answer, platform admins see "Vault unreachable since ..." and a deploy to an offline target agent names Vault as the likely reason.
- Target agents finish running jobs and retry the login. Their identity token expires within 15 minutes; then they count as offline, deploys get `409`, and auto-deploys and preview teardowns wait.
- Executor Jobs fail at their first secret read with Vault's error.

## How secrets are handled

- An executor Job logs in with its service account token, a target agent with its projected token or its AppRole file. Both re-log in before the token expires.
- They write secret material with mode `0600` to an in-memory directory, one per job, and remove it afterwards.
- The job spec carries no secret paths and no values. A target agent derives its path from its own Vault identity, so the server cannot point it at another target.
- Deployment tools get an explicit environment: the Vault token and the target agent's settings never reach `helm`, `kubectl` or `docker compose`.
- Vault error messages never contain secret data; YAML errors in secret values are reported without their content.
- Turn on a Vault audit device: it records every read outside simple-cd.

For local development the executor and the target agent also accept `VAULT_TOKEN`, see [local development](../contributors/development.md).
