---
title: Installation
parent: Administrators
nav_order: 1
---

# Installation with the Helm chart
{: .no_toc }

1. TOC
{:toc}

## Prerequisites

- A Kubernetes cluster for simple-cd itself, with a [Gateway API](https://gateway-api.sigs.k8s.io/) implementation and a Gateway that terminates TLS. The chart attaches simple-cd to that Gateway with an HTTPRoute.
- A PostgreSQL database and a user that may create tables. simple-cd runs its migrations at start.
- The [Keycloak client](keycloak.md), the [GitHub App](github-app.md) and the [Vault setup](vault.md), best with the [Terraform modules](terraform.md).
- Network access from the simple-cd pods to Postgres, Keycloak, the GitHub API, your OCI registries, Vault and the Kubernetes API.
- For [target agents](target-agents.md): outbound HTTPS from each target agent to the server, Vault and the registries.
- For push targets only: network access from the executor pods to Vault, the target clusters and the target VMs.

## Images

The release workflow publishes three images for `linux/amd64` and `linux/arm64`:

| Image | Contents |
|---|---|
| `ghcr.io/mtze/simple-cd` | the server with the embedded UI (distroless, runs as uid 65532) |
| `ghcr.io/mtze/simple-cd-executor` | the executor and the target agent (`agent` argument) with `helm`, `kubectl`, the `ssh` client, the Docker CLI and the Compose plugin |
| `ghcr.io/mtze/simple-cd-executor-ansible` | the executor with `ansible-core`, `git` and the `ssh` client, for Ansible targets |

The target agent has its own chart, `deploy/helm/simple-cd-agent`, installed once per Helm target, see [Target agents](target-agents.md).

## Server secrets

The server reads its own secrets from Vault at `secret/simple-cd/server`, with the Kubernetes auth role `simple-cd-server` that the [Terraform module](terraform.md) creates.
There is no Kubernetes Secret for them.
Write them before you install the chart:

| Key | Content |
|---|---|
| `database_url` | Postgres URL, e.g. `postgres://simplecd:...@db.example.org:5432/simplecd?sslmode=require` |
| `oidc_client_secret` | the client secret of the Keycloak client |
| `github_private_key` | the GitHub App private key (PEM) |
| `github_webhook_secret` | the GitHub App webhook secret |
| `registry_auth` | optional: a Docker `config.json` with credentials for private registries |

```sh
vault kv put secret/simple-cd/server \
  database_url='postgres://simplecd:secret@db.example.org:5432/simplecd?sslmode=require' \
  oidc_client_secret='...' \
  github_private_key=@simple-cd.private-key.pem \
  github_webhook_secret='...' \
  registry_auth=@registry-config.json
```

The server reads them once at start, so restart it after a change.
With the Terraform module [`keycloak`](terraform.md#module-keycloak), `oidc_client_secret` comes from its output.
At start it also asks Vault for its own capabilities on target secrets and refuses to start when its token could read one, for example a root token.
A `SIMPLECD_*` environment variable or its `_FILE` variant still wins over Vault, see [environment](../reference/environment.md).

The server uses `registry_auth` only to check that images and charts exist.
Target clusters pull images with their own credentials, and Helm targets log in to the chart registry with `registry_username` and `registry_password` from their [Vault secret](vault.md#keys-of-a-target-secret).

## Values

The chart lives in the repository at `deploy/helm/simple-cd`.

| Value | Default | Meaning |
|---|---|---|
| `baseURL` | `https://cd.example.org` | public URL of simple-cd, used for the OIDC redirect, cookies, the CSRF origin check and log links |
| `replicaCount` | `2` | server replicas, see [scaling](operations.md#scaling) |
| `image.repository`, `image.tag`, `image.pullPolicy` | `ghcr.io/mtze/simple-cd`, chart `appVersion`, `IfNotPresent` | server image |
| `executor.enabled` | `true` | run push targets as executor Jobs. `false`: the server deploys through target agents only, and the chart creates no executor namespace, service accounts or Role |
| `executor.image` | `ghcr.io/mtze/simple-cd-executor` | executor image for Helm and Compose push targets |
| `executor.ansibleImage` | `ghcr.io/mtze/simple-cd-executor-ansible` | executor image for Ansible |
| `executor.tag` | chart `appVersion` | tag of both executor images |
| `executor.namespace` | `simple-cd-executors` | namespace of the executor Jobs and their service accounts (`SIMPLECD_JOB_NAMESPACE`) |
| `executor.createNamespace` | `true` | create that namespace, with Pod Security `restricted` enforced |
| `executor.serviceAccountAnnotations` | `{}` | annotations for every per-target service account |
| `vault.address` | `https://vault.example.org` | Vault URL (`VAULT_ADDR`). Executor Jobs run in `executor.namespace`, so an in-cluster Vault needs its full service name, for example `http://vault.vault.svc:8200` |
| `vault.role` | `simple-cd-executor` | Kubernetes auth role of the executor Jobs |
| `vault.serverRole` | `simple-cd-server` | Kubernetes auth role of the server, which reads `<kvMount>/<prefix>/server` |
| `vault.tokenReview` | `false` | `true` for a Vault outside this cluster: binds `system:auth-delegator` to the server's and the executor service accounts, so Vault reviews their logins with their own tokens |
| `vault.authMount` | `simple-cd-kubernetes` | Kubernetes auth mount path |
| `vault.kvMount` | `secret` | existing KV v2 mount |
| `vault.prefix` | `simple-cd` | path below the mount; target secrets live at `<kvMount>/<prefix>/targets/<id>` |
| `vault.namespace` | `""` | Vault Enterprise namespace |
| `oidc.issuer` | `https://keycloak.example.org/realms/main` | Keycloak realm URL |
| `oidc.clientID` | `simple-cd` | Keycloak client ID; roles are read from this client |
| `oidc.sessionTTL` | `4h` | session lifetime |
| `oidc.roleRefresh` | `5m` | how often the server refreshes the roles of a session from Keycloak; `0` reads them at login only |
| `oidc.mcpClientID` | `""` | public Keycloak client of MCP clients; turns on the [MCP endpoint](../reference/mcp.md), see [Keycloak](keycloak.md#mcp-client-optional) |
| `github.appID` | `""` (required) | GitHub App ID |
| `github.apiURL` | `https://api.github.com` | GitHub API URL, change for GitHub Enterprise Server |
| `github.gitSSHHost` | `github.com` | SSH host for cloning Ansible playbooks from the app repository |
| `config` | one default registry, no targets | the [target configuration](configuration.md), rendered into a ConfigMap |
| `configFragments.enabled` | `false` | also read projects and targets from labelled ConfigMaps in the release namespace, see [project fragments](configuration.md#project-fragments) |
| `service.type`, `service.port` | `ClusterIP`, `80` | Service |
| `httpRoute.enabled`, `parentRefs`, `hostnames`, `annotations` | `false`, `[]`, `[cd.example.org]`, `{}` | HTTPRoute (`gateway.networking.k8s.io/v1`); `parentRefs` names your Gateway and is required when enabled |
| `networkPolicy.enabled`, `egress` | `false`, `[]` | a NetworkPolicy for the server pods: ingress to the http port, egress only to DNS and the `egress` rules; list Postgres, Keycloak, Vault, the Kubernetes API, GitHub and the registries there |
| `extraEnv` | `[]` | additional environment variables for the server, see the [environment reference](../reference/environment.md) |
| `resources` | requests 50m CPU, 64Mi; limit 256Mi | server pod resources |
| `podAnnotations`, `nodeSelector`, `tolerations`, `affinity` | empty | scheduling |

A minimal values file:

```yaml
baseURL: https://cd.example.org
github:
  appID: "123456"
oidc:
  issuer: https://keycloak.example.org/realms/main
vault:
  address: https://vault.example.org
httpRoute:
  enabled: true
  parentRefs:
    - {name: public, namespace: gateway-system, sectionName: https}
  hostnames: [cd.example.org]
config:
  defaults:
    registries: [ghcr.io/example/]
  targets:
    - id: app-test
      project: example/app
      type: helm
      agent: true
      lockable: true
      namespace: app
```

With Terraform, the module outputs fill `vault` and `config.targets`, see the [example](terraform.md#example).

Install from a checkout of a release tag:

```sh
git clone --branch v0.1.0 https://github.com/Mtze/simple-cd.git
helm upgrade --install simple-cd simple-cd/deploy/helm/simple-cd \
  --namespace simple-cd --values my-values.yaml
```

The chart's `appVersion` is the default tag of all three images, so a checkout of a tag installs the images of that release.
To run a build of `main` instead, set `image.tag` and `executor.tag` to `edge` (the latest commit) or `sha-<commit>` (one commit).
Update the server before its target agents: target agents accept older servers.

## What the chart creates

| Object | Purpose |
|---|---|
| Deployment | the server pods, non-root (uid 65532), read-only root filesystem, all capabilities dropped, `RuntimeDefault` seccomp profile. `/readyz` is the readiness probe, `/healthz` the liveness probe. |
| ConfigMap `<release>-config` | `config.yaml` from `values.config`, mounted at `/config` |
| ServiceAccount `<release>` | the server's identity |
| Namespace `simple-cd-executors` | holds the executor Jobs and their service accounts, Pod Security `restricted` enforced |
| one ServiceAccount per push target in `simple-cd-executors` | named like the target, the identity of its executor Jobs for the Vault login. They have no Kubernetes permissions |
| Role and RoleBinding in `simple-cd-executors` | the server may create, get, list and delete Jobs, read pods and pod logs, and get service accounts there, nowhere else |
| Role and RoleBinding `<release>-config-fragments` | only with `configFragments.enabled`: the server may list and patch ConfigMaps in its own namespace, to read project fragments and write their receipt |
| Service, optional HTTPRoute | HTTP on port 8080 behind the Service; the route sends all paths of the host names to it |

The namespace, the service accounts and the Role in `simple-cd-executors` only with `executor.enabled`.
A push target added outside `values.config` needs its service account; until it exists, its deployments fail with "service account <id> is missing".

### Gateway

The chart creates no Gateway; the platform usually runs a shared one.
The listener the route attaches to must allow routes from the release namespace (`allowedRoutes.namespaces`), and TLS terminates there:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: public, namespace: gateway-system}
spec:
  gatewayClassName: <your implementation>
  listeners:
    - name: https
      protocol: HTTPS
      port: 443
      hostname: cd.example.org
      tls:
        certificateRefs: [{name: cd-example-org-tls}]
      allowedRoutes:
        namespaces: {from: All}
```

The deployment log and the live updates (`/api/events`) in the UI are Server-Sent Events streams; the log stays open while a deployment runs, the updates as long as the page is open, with a keepalive every 25 seconds.
Each target agent holds a stream to `/agent/v1/stream` for up to 15 minutes, with a ping every 15 seconds.
If your Gateway implementation limits request duration or idle time, allow at least the longest job timeout of your targets and 15 minutes.

To keep the UI internal while target agents connect over the internet, add a second HTTPRoute on a public host name that only matches the path prefix `/agent/v1`.

## Check the installation

1. `kubectl -n simple-cd get pods` shows the pods ready. The logs are JSON lines and show `simple-cd listening`.
2. Open `baseURL`. You are redirected to Keycloak and back.
3. In the GitHub App settings, **Advanced > Recent deliveries** shows successful deliveries (status 202 or 204).
4. Log in as a platform admin and open **Admin**. No config error or Vault banner appears.
5. **Admin > Agents** shows every target agent connected and its checks passing.

## Validate the target configuration in CI

Keep the target configuration in a Git repository and check it in CI before rolling it out:

```sh
docker run --rm -v "$PWD":/work ghcr.io/mtze/simple-cd:0.1.0 validate /work/config.yaml
# ok: 2 projects, 5 targets
```

`validate` prints every problem at once and exits with status 1 when the file is invalid.
