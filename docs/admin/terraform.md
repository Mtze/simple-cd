---
title: Terraform
parent: Administrators
nav_order: 4.2
---

# Setup with Terraform
{: .no_toc }

Four Terraform modules in `deploy/terraform/` set up Vault, Keycloak, every target and every project ([ADR 0017](../adr/0017-setup-with-terraform-modules.md), [ADR 0018](../adr/0018-project-fragments-in-configmaps.md)).
They use the `hashicorp/vault`, `hashicorp/kubernetes`, `hashicorp/helm`, `hashicorp/time` and `keycloak/keycloak` providers; simple-cd has no provider of its own.
OpenTofu works too.

## Two layouts

| | One configuration | One configuration per project |
|---|---|---|
| For | a small installation, one state | an operations team that sets up every project on its own, each with its own state |
| Instance | `vault`, `keycloak`, the simple-cd release | the same |
| Targets | `target` blocks in the same configuration | `target` blocks in the project's configuration |
| Projects reach simple-cd | as entries of the configuration file in the chart values | as [project fragments](configuration.md#project-fragments), written by the module `project` |
| Example | `deploy/terraform/examples/complete` | `deploy/terraform/examples/project`, next to `complete` for the instance |

Both work at the same time: the configuration file and project fragments add up.
A project's configuration reads nothing from the state of the instance.
It needs the providers for Vault, for Keycloak, for the cluster that runs simple-cd and for the clusters it deploys to.

1. TOC
{:toc}

## Module `vault`

Apply it once per Vault.
It creates, all named with the prefix `simple-cd`:

- the policies `simple-cd-server`, `simple-cd-executor`, `simple-cd-agent` and `simple-cd-admin` from `deploy/terraform/vault/policies/`, see [Vault](vault.md#policies);
- the Kubernetes auth mount `simple-cd-kubernetes` for the cluster that runs simple-cd, with the roles `simple-cd-server` and `simple-cd-executor`;
- the AppRole mount `simple-cd-approle` for Compose target agents;
- one JWT auth mount `simple-cd-jwt-<cluster>` per entry of `clusters`;
- the OIDC key `simple-cd` and the role `simple-cd-agent` for [identity tokens](vault.md#identity-tokens).

It does not create the KV mount and never writes `identity/oidc/config`, whose issuer applies to every role on the Vault.

| Input | Default | Meaning |
|---|---|---|
| `kubernetes_host` | | API server URL of the cluster that runs simple-cd |
| `kubernetes_ca_cert` | `null` | its CA as PEM; `null` when Vault runs inside that cluster |
| `kv_mount`, `prefix` | `secret`, `simple-cd` | an existing KV v2 mount and the path below it |
| `server_namespace`, `server_service_account` | `simple-cd`, `simple-cd` | the server's identity |
| `executor_namespace` | `simple-cd-executors` | where executor Jobs run |
| `clusters` | `{}` | clusters with Helm target agents: `name => { jwks_url }` or `{ pubkeys = [PEM, ...] }`, optional `issuer` |

Outputs: `kv_mount`, `prefix`, `approle`, `clusters`, `kubernetes` (mount paths and accessors), `agent_policy`, and `server_values` for the chart's `vault.*` values.
Pass the whole module to `target` as `vault`.

For `clusters`, prefer `jwks_url` where Vault reaches the cluster's `/openid/v1/jwks`.
Otherwise give the service account signing public keys as PEM; Vault takes no JWKS here.
`simple-cd vault jwt-config` converts the key set, and nobody needs access to the control plane:

```sh
kubectl get --raw /openid/v1/jwks | simple-cd vault jwt-config > aet-dev.pem
```

When the cluster rotates its signing key, run it again while the cluster publishes both keys and apply.

## Module `target`

Apply it once per target.

| Input | Default | Meaning |
|---|---|---|
| `id`, `type` | | target id; `helm`, `compose` or `ansible` |
| `project` | `null` | `owner/repo` for an entry of the configuration file; leave it out for the module `project` |
| `agent` | `true` | `false` makes a push target: the module creates nothing and returns the entry with `push: true`. Ansible targets are always push targets |
| `vault` | `null` | the `vault` module. `null` finds the mounts by the names that module gives them (`simple-cd-approle`, `simple-cd-jwt-<cluster>`, the policy `simple-cd-agent`), for a configuration without that module's state |
| `kv_mount`, `prefix` | `secret`, `simple-cd` | without `vault`: the same values as in the `vault` module |
| `server`, `vault_address` | | URLs as the target agent reaches them; required with an agent |
| `cluster` | | Helm: a key of the `vault` module's `clusters` |
| `namespace`, `previews` | | Helm: the target namespace, or `previews = true` |
| `create_namespace` | `true` | Helm: create the target namespace with Pod Security labels |
| `pod_security` | `baseline` | Helm: the level enforced in the target or preview namespaces |
| `install` | `true` | Helm: install the target agent; `false` returns `helm_command` instead |
| `registries` | `[]` | prefixes the target agent allows for charts and images |
| `dir` | `/opt/simple-cd/<id>` | Compose: the target directory |
| `approle_cidrs` | `[]` | Compose: bind the AppRole to these CIDRs, only for VMs that Vault sees directly |
| `chart`, `chart_version`, `image`, `image_tag`, `chart_values` | | the target agent's chart and image; `chart_values` merges last |
| `config` | `{}` | more fields of the target's entry, such as `lockable`, `role`, `url`, `autoDeploy` |

The fields of the target's entry are inputs too, checked at `terraform plan`:

| Input | Entry field | Meaning |
|---|---|---|
| `role` | `role` | an extra Keycloak client role needed to deploy |
| `url` | `url` | where people open the environment; `{pr}` only with `previews` |
| `lockable`, `lock_duration` | `lockable`, `lockDuration` | locks |
| `job_timeout` | `jobTimeout` | how long one deployment may run |
| `auto_deploy` | `autoDeploy` | `{ from = ["branch"], branches = ["main"] }` |
| `mcp` | `mcp` | `false` keeps coding agents from changing the target |
| `release`, `values` | `release`, `values` | Helm: release name and inline values, never secrets |
| `preview_ttl` | `previewTTL` | previews |
| `host` | `host` | Compose push targets |
| `ansible` | `ansible` | Ansible: `{ source, inventory, ref, playbook }` |
| `config` | any | fields the module does not know yet, merged last |

See the [configuration reference](configuration.md#targets) for what each field does.
Rules across targets, such as unique ids and allowed registries, stay with the server.

It creates the Vault entity `simple-cd-agent-<id>` with the metadata `target`, its alias and a JWT role (Helm) or an AppRole (Compose).
For Helm it also creates the target agent's namespace, the target namespace and its release through the providers of that cluster.
For Compose it creates nothing on the VM.

| Output | Content |
|---|---|
| `config` | the target's entry, for `targets` in the configuration file or for the module `project` |
| `helm_command` | Helm with `install = false`: the commands that install the target agent by hand |
| `vm_setup` | Compose: the commands for the VM, with the `role_id` filled in |
| `approle_role_id` | Compose: the AppRole `role_id` |

Removing a module block removes the target's identity and target agent; a running target agent loses access to its secret at once.

## Module `project`

Apply it once per project, in the project's own configuration.
It needs the `kubernetes` provider of the cluster that runs simple-cd and the `keycloak` provider.

| Input | Default | Meaning |
|---|---|---|
| `project` | | `owner/repo` |
| `targets` | `[]` | the `config` outputs of the project's `target` modules |
| `registries`, `push` | `null` | like [`projects`](configuration.md#projects) in the configuration file |
| `namespace` | `simple-cd` | the namespace of simple-cd |
| `name` | `simple-cd-project-<owner>-<repo>` | name of the ConfigMap |
| `executor_namespace` | `simple-cd-executors` | where push targets get their service account |
| `wait` | `15s` | how long `apply` waits after a change before it checks the server's receipt; the server reads fragments every 10 seconds |
| `realm_id`, `client_id` | , `simple-cd` | the realm and the server's Keycloak client |
| `developers`, `maintainers` | `[]` | ids of the Keycloak groups that get the project's two roles |
| `deployers` | `{}` | target role => group ids, for targets with a `role` |

It creates:

- the [project fragment](configuration.md#project-fragments): a ConfigMap with the label `simple-cd/config: project`. After a change `apply` waits `wait` and then checks that the server's receipt names the hash of what the module wrote. simple-cd needs `configFragments.enabled`.
- the service account of every push target in the executor namespace;
- the client roles `project:<owner>/<repo>:developer` and `:maintainer` and every target `role`, with the descriptions that **Admin > Roles** shows;
- the assignment of those roles to the groups. Other roles of a group stay. The groups themselves are yours: create them in the same configuration or pass existing ones.

| Output | Content |
|---|---|
| `name` | name of the ConfigMap |
| `fragment` | the `project.yaml`, for `simple-cd validate` in CI |
| `roles` | the client roles: name => description |

When the server rejects the fragment, `apply` fails with the server's reason, and so does every `terraform plan` until the fragment fits.
The reason is also in the annotation `simple-cd/error` of the ConfigMap and under **Admin > Fragments**.
The rejected content never becomes active: the project stays on what the server accepted last.
When the receipt is only late, for example while the server restarts, apply again: the check runs once more without another wait.

Removing the module block removes the project from simple-cd (its history stays) and deletes its roles in Keycloak with every assignment.

## Module `keycloak`

Apply it once per simple-cd instance.

| Input | Default | Meaning |
|---|---|---|
| `realm_id` | | the realm that holds the users |
| `url` | | public URL of simple-cd |
| `client_id` | `simple-cd` | the server's client, the chart's `oidc.clientID` |
| `mcp_client_id` | `simple-cd-mcp` | the public client of MCP clients, the chart's `oidc.mcpClientID`; `null` creates none |
| `mcp_redirect_uris` | Claude Code with `--callback-port 8976` | loopback redirect URIs of the MCP clients people use |
| `platform_admins`, `viewers` | `[]` | ids of the groups that get `platform-admin` and `viewer` |

It creates what [Keycloak](keycloak.md) describes: the confidential client with PKCE, the mapper `client roles in ID token`, the public MCP client, and the roles `platform-admin` and `viewer`.
Project and target roles come from the module `project`, or from **Admin > Roles** for projects in the configuration file.

| Output | Content |
|---|---|
| `client_id`, `mcp_client_id` | for the chart's `oidc` values |
| `client_secret` | sensitive: the server's client secret |
| `roles` | the client roles: name => description |

Keycloak generates the client secret, and the provider keeps it in the state.
Put it into the server's Vault secret once, and again after a rotation:

```sh
terraform output -raw oidc_client_secret | vault kv patch secret/simple-cd/server oidc_client_secret=-
```

Terraform does not write it there itself: `vault_kv_secret_v2` owns a whole secret and would pull the database URL and the GitHub App key into the state.

## Example

`deploy/terraform/examples/complete` holds a full configuration of an instance with Vault, Keycloak, a Helm target, a preview target, a Compose target, a push target and the simple-cd release.
`deploy/terraform/examples/project` is one project's own configuration with two groups, two targets and the module `project`.
`e2e/terraform-project/main.tf` applies `project` and `keycloak` in the end-to-end test.
`e2e/terraform/main.tf` applies the modules in the end-to-end test.
The core of it:

```hcl
module "vault" {
  source             = "github.com/Mtze/simple-cd//deploy/terraform/vault?ref=v0.2.0"
  kubernetes_host    = "https://k8s.example.org:6443"
  kubernetes_ca_cert = var.simple_cd_cluster_ca
  clusters           = { aet-dev = { jwks_url = "https://k8s.aet-dev.example.org/openid/v1/jwks" } }
}

module "app_test" {
  source        = "github.com/Mtze/simple-cd//deploy/terraform/target?ref=v0.2.0"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault         = module.vault
  server        = "https://cd.example.org"
  vault_address = "https://vault.example.org"
  id            = "app-test"
  project       = "example/app"
  type          = "helm"
  cluster       = "aet-dev"
  namespace     = "app"
  registries    = ["ghcr.io/example"]
}

resource "helm_release" "simple_cd" {
  name      = "simple-cd"
  chart     = "simple-cd/deploy/helm/simple-cd"
  namespace = "simple-cd"
  values = [yamlencode({
    vault = {
      address   = "https://vault.example.org"
      authMount = module.vault.server_values.auth_mount
      role      = module.vault.server_values.executor_role
      kvMount   = module.vault.kv_mount
      prefix    = module.vault.prefix
    }
    config = {
      defaults = { registries = ["ghcr.io/example/"] }
      targets  = [module.app_test.config]
    }
  })]
}
```

A push target in the list needs `push = true` in `defaults` or its project, see [configuration](configuration.md#defaults).
An installation that does not manage the simple-cd release with Terraform writes the `config` outputs into its configuration file another way.

### Check before the apply

Render the `config` outputs into a file in CI and run `simple-cd validate` on it, the same check the server runs.
For a project's own configuration, check its fragment together with the configuration file of the instance:

```sh
terraform output -raw fragment > project.yaml
simple-cd validate config.yaml project.yaml
```

## What stays outside Terraform

- **Secret values:** `vault kv put secret/simple-cd/targets/<id> ...` by people with the `simple-cd-admin` policy, see [Vault](vault.md#keys-of-a-target-secret).
- **AppRole secret-ids** of Compose target agents: `vault write -f -field=secret_id auth/simple-cd-approle/role/<id>/secret-id`, once per VM and again to rotate.
- **The VM side** of a Compose target: the Ansible role `compose_agent` or the `vm_setup` commands, see [Target agents](target-agents.md#compose-target-agent).

## State hygiene

- The state holds no secret values and no secret-ids, only names, accessors, the `role_id` and the configuration entries. Keep it that way: never pass secrets as module inputs.
- One exception: the state of the configuration with the module `keycloak` holds the OIDC client secret, because the Keycloak provider stores it. Whoever reads that state can log in as the simple-cd client. The states of project configurations hold no secret.
- Whoever applies holds admin rights on simple-cd's objects in Vault, on the target clusters and on the configuration at once. Only platform admins apply; project teams open pull requests with their module block.
- Protect the state and the pipeline like the configuration repository.
- `terraform plan` shows changes made by hand to policies, mounts and roles.
- Whoever applies `project` or `keycloak` needs the right to manage clients and roles in the realm. The server itself holds no admin rights in Keycloak.

### Vault paths the modules write

| Module | Paths |
|---|---|
| `vault` | `sys/policies/acl/simple-cd-*`, `sys/auth/simple-cd-kubernetes`, `sys/auth/simple-cd-approle`, `sys/auth/simple-cd-jwt-*`, `auth/simple-cd-kubernetes/config`, `auth/simple-cd-kubernetes/role/*`, `auth/simple-cd-jwt-*/config`, `identity/oidc/key/simple-cd`, `identity/oidc/role/simple-cd-agent` |
| `target` | `identity/entity` and `identity/entity-alias` (by id), `auth/simple-cd-jwt-<cluster>/role/<id>` or `auth/simple-cd-approle/role/<id>` |

Vault's entity endpoints work on ids, so no narrower policy can limit Terraform to simple-cd's entities.
