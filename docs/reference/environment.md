---
title: Environment variables
parent: Reference
nav_order: 3
---

# Environment variables
{: .no_toc }

The Helm charts set all of these for you; this page is for custom deployments and debugging.

1. TOC
{:toc}

## Server (`simple-cd`)

### Commands

| Command | Does |
|---|---|
| `simple-cd` or `simple-cd serve` | runs the server (migrations first) |
| `simple-cd validate <config.yaml>` | checks a target configuration and prints `ok: <n> projects, <m> targets`, exit status 1 on errors |
| `simple-cd vault jwt-config` | reads a cluster's service account key set (`kubectl get --raw /openid/v1/jwks`) on stdin and prints its keys as PEM for the `clusters` variable of the `vault` Terraform module |
| `simple-cd migrate` | applies database migrations and exits; needs only `SIMPLECD_DATABASE_URL` |

### `_FILE` variants

Every `SIMPLECD_*` setting of the server below also accepts `<NAME>_FILE`: the path of a file whose content (trimmed) is the value.
`_FILE` wins over the plain variable, and both win over the server's secret in Vault.
An unreadable file stops the server.
The pass-through variables for the executor (`VAULT_*`, `SIMPLECD_VAULT_*`) are read directly and have no `_FILE` variant.

### Settings

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `SIMPLECD_CONFIG` | yes | | path of the [target configuration](../admin/configuration.md) |
| `SIMPLECD_CONFIG_FRAGMENTS` | no | | `true` also reads [project fragments](../admin/configuration.md#project-fragments) from ConfigMaps in the server's own namespace. Needs to run in Kubernetes with the right to list and patch ConfigMaps there. |
| `SIMPLECD_DATABASE_URL` | yes | | Postgres connection URL |
| `SIMPLECD_BASE_URL` | yes | | public URL, e.g. `https://cd.example.org`. Used for the OIDC redirect (`/auth/callback`), the post logout redirect, the CSRF origin check, cookie flags and HSTS (with `https://`) and log links on GitHub. |
| `SIMPLECD_OIDC_ISSUER` | yes | | Keycloak realm URL |
| `SIMPLECD_OIDC_CLIENT_ID` | yes | | Keycloak client ID; roles are read from `resource_access.<client id>.roles` |
| `SIMPLECD_OIDC_CLIENT_SECRET` | yes | | Keycloak client secret |
| `SIMPLECD_MCP_CLIENT_ID` | no | | public Keycloak client of MCP clients ([setup](../admin/keycloak.md#mcp-client-optional)); turns on the [MCP endpoint](mcp.md). Empty: `/mcp` answers `404` |
| `SIMPLECD_GITHUB_APP_ID` | yes | | GitHub App ID (a number) |
| `SIMPLECD_GITHUB_PRIVATE_KEY` | yes | | GitHub App private key, PEM (PKCS#1 or PKCS#8 RSA) |
| `SIMPLECD_GITHUB_WEBHOOK_SECRET` | yes | | GitHub App webhook secret |
| `SIMPLECD_SESSION_TTL` | no | `4h` | session lifetime, Go duration or days (`1d`) |
| `SIMPLECD_ROLE_REFRESH` | no | `5m` | how old the roles of a session may get before the server refreshes them from Keycloak ([Keycloak](../admin/keycloak.md#roles)); `0` reads them at login only |
| `SIMPLECD_LISTEN` | no | `:8080` | listen address |
| `SIMPLECD_GITHUB_API_URL` | no | `https://api.github.com` | GitHub API base URL, for GitHub Enterprise Server |
| `SIMPLECD_GIT_SSH_HOST` | no | `github.com` | SSH host for cloning app repositories for Ansible targets with `source: repo` |
| `SIMPLECD_REGISTRY_AUTH_FILE` | no | | Docker `config.json` with registry credentials for the existence checks |
| `SIMPLECD_REGISTRY_CHECK` | no | `on` | `off` disables all registry checks. Local development only. |
| `SIMPLECD_REGISTRY_PLAIN_HTTP` | no | | comma-separated registry hosts (`host:port`) reached over http instead of https, for checks and `helm`. Test setups only, such as the [end-to-end test](../contributors/testing.md#end-to-end-test). |
| `SIMPLECD_RUNNER` | no | `kubernetes` | `kubernetes` (Jobs) or `process` (local child process, single replica, development only) |
| `SIMPLECD_EXECUTOR_IMAGE` | no | | executor image for push targets. Empty with the `kubernetes` runner: the server deploys through [target agents](../admin/target-agents.md) only, and a push target shows as a configuration error |
| `SIMPLECD_EXECUTOR_ANSIBLE_IMAGE` | no | `SIMPLECD_EXECUTOR_IMAGE` | executor image for Ansible targets |
| `SIMPLECD_JOB_NAMESPACE` | no | the server pod's namespace | namespace for executor Jobs; the chart sets `simple-cd-executors`. Each Job runs as the service account named like its target, which must exist there |
| `SIMPLECD_EXECUTOR_BINARY` | no | `simple-cd-executor` | executor binary for the `process` runner |
| `VAULT_ADDR` | with target agents or `SIMPLECD_VAULT_SERVER_ROLE` | | Vault base URL. The server loads the public keys of target agents' identity tokens from it, asks `sys/health` every 30 seconds for the admin banner and passes it to the executor |
| `SIMPLECD_VAULT_SERVER_ROLE` | no | | Kubernetes auth role of the server. Set (the chart sets `simple-cd-server`): the server logs in to Vault at start and reads `SIMPLECD_DATABASE_URL`, `SIMPLECD_OIDC_CLIENT_SECRET`, `SIMPLECD_GITHUB_PRIVATE_KEY`, `SIMPLECD_GITHUB_WEBHOOK_SECRET` and the registry credentials from `<kv mount>/<prefix>/server` ([keys](../admin/installation.md#server-secrets)). It refuses to start when its token could read a target's secret |
| `SIMPLECD_VAULT_AUTH_MOUNT`, `SIMPLECD_VAULT_KV_MOUNT`, `SIMPLECD_VAULT_PREFIX`, `VAULT_NAMESPACE`, `SIMPLECD_SA_TOKEN_FILE` | no | as for the executor below | the Vault login and paths of the server, used with `SIMPLECD_VAULT_SERVER_ROLE` |

`SIMPLECD_EXECUTOR_SERVICE_ACCOUNT` is gone: executor Jobs run as the service account named like their target.

### Passed through to the executor

The server copies these from its own environment into every executor run, if set:

| Variable | Meaning |
|---|---|
| `VAULT_ADDR` | Vault base URL |
| `VAULT_NAMESPACE` | Vault Enterprise namespace |
| `SIMPLECD_VAULT_ROLE` | Vault Kubernetes auth role |
| `SIMPLECD_VAULT_AUTH_MOUNT` | Vault Kubernetes auth mount |
| `SIMPLECD_VAULT_KV_MOUNT` | KV v2 mount of the secrets |
| `SIMPLECD_VAULT_PREFIX` | path below the KV mount |
| `SIMPLECD_REGISTRY_PLAIN_HTTP` | registries `helm` reaches over http |
| `VAULT_TOKEN` | only with the `process` runner, for local development |

The Kubernetes runner reads `KUBERNETES_SERVICE_HOST`, `KUBERNETES_SERVICE_PORT` and the pod's service account files, which Kubernetes provides.

## Executor (`simple-cd-executor`)

| Variable | Default | Meaning |
|---|---|---|
| `SIMPLECD_SPEC` | | the deployment as JSON, set by the server (at most 120 KiB) |
| `VAULT_ADDR` | | Vault base URL, required |
| `VAULT_TOKEN` | | a Vault token; when set, Kubernetes auth is skipped (local development) |
| `VAULT_NAMESPACE` | | Vault Enterprise namespace |
| `SIMPLECD_VAULT_ROLE` | `simple-cd-executor` | Vault Kubernetes auth role |
| `SIMPLECD_VAULT_AUTH_MOUNT` | `simple-cd-kubernetes` | Vault Kubernetes auth mount |
| `SIMPLECD_VAULT_KV_MOUNT` | `secret` | KV v2 mount; the target's secret is `<mount>/<prefix>/targets/<target id>` |
| `SIMPLECD_VAULT_PREFIX` | `simple-cd` | path below the KV mount |
| `SIMPLECD_SA_TOKEN_FILE` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | service account token for the Vault login |
| `SIMPLECD_SECRETS_DIR` | `/secrets` | where secret material is written (mode `0600`, an in-memory volume in Jobs) |

The executor prints its progress as lines starting with `==>`, ends with `==> Done` or `==> FAILED: <reason>` and exits with status 0, 1 (deployment failed) or 2 (invalid spec).

## Target agent (`simple-cd-executor agent`)

The [target agent](../admin/target-agents.md) is the executor binary with the argument `agent`.
It takes its target id from its Vault identity, not from a setting.
Setting `SIMPLECD_AGENT_NAMESPACE` or `SIMPLECD_AGENT_PREVIEWS` makes it a Helm target agent; without both it is a Compose target agent.

| Variable | Default | Meaning |
|---|---|---|
| `SIMPLECD_AGENT_SERVER` | | URL of the simple-cd server, required |
| `VAULT_ADDR` | | Vault base URL, required |
| `VAULT_NAMESPACE` | | Vault Enterprise namespace |
| `SIMPLECD_AGENT_VAULT_AUTH` | | required: `jwt:<mount>/<role>` (Helm), `approle:<mount>:<file>` (Compose, a file with the lines `role_id=...` and `secret_id=...`) or `token` (`VAULT_TOKEN`, local development) |
| `SIMPLECD_AGENT_VAULT_TOKEN_FILE` | `/var/run/secrets/vault/token` | the projected service account token for `jwt:` |
| `SIMPLECD_AGENT_REGISTRIES` | | required, comma-separated prefixes of allowed charts (Helm) and images (Compose) |
| `SIMPLECD_AGENT_SLOTS` | `2` | jobs at once, for example several previews |
| `SIMPLECD_AGENT_NAMESPACE` | | Helm: the target namespace |
| `SIMPLECD_AGENT_PREVIEWS` | | Helm: `true` for a preview target; not together with `SIMPLECD_AGENT_NAMESPACE` |
| `SIMPLECD_AGENT_PREVIEW_POD_SECURITY` | `baseline` | Helm previews: the Pod Security level of new preview namespaces |
| `SIMPLECD_AGENT_DIR` | `/opt/simple-cd/<target id>` | Compose: the target directory, an absolute path |
| `SIMPLECD_AGENT_COMPOSE_ALLOW` | | Compose: comma-separated `service=hash` exceptions from the [Compose policy](../admin/target-agents.md#compose-policy) |
| `SIMPLECD_AGENT_CA_FILE` | | PEM file with a private CA for the server, Vault and registries |
| `SIMPLECD_REGISTRY_PLAIN_HTTP` | | comma-separated registry hosts (`host:port`) reached over http, as for the executor. Test setups only |
| `SIMPLECD_VAULT_KV_MOUNT`, `SIMPLECD_VAULT_PREFIX` | `secret`, `simple-cd` | as for the executor |
| `SIMPLECD_SECRETS_DIR` | `/secrets` | job secrets, one subdirectory per job, removed after it |
| `HOME` | `/tmp` | one subdirectory per job is the tools' `HOME` |
| `DOCKER_CONFIG` | | Compose: directory of the `config.json` with registry logins; else `$HOME/.docker` or the user's home |

The target agent passes none of its own environment to `helm`, `kubectl` or `docker compose`, except `PATH`, proxies, CA settings, `DOCKER_HOST` and `KUBERNETES_SERVICE_HOST`/`_PORT`.
It exits with status 2 on invalid settings.
