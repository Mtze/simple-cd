---
title: Terraform
parent: Administrators
nav_order: 4.2
---

# Setup with Terraform
{: .no_toc }

Two Terraform modules in `deploy/terraform/` set up Vault and every target ([ADR 0017](../adr/0017-setup-with-terraform-modules.md)).
They use the `hashicorp/vault`, `hashicorp/kubernetes` and `hashicorp/helm` providers; simple-cd has no provider of its own.
The target configuration stays a file: Terraform renders it from the modules' outputs into the chart values.
OpenTofu works too.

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
| `id`, `project`, `type` | | target id, `owner/repo`, `helm` or `compose` |
| `agent` | `true` | `false` makes a push target: the module creates nothing and returns the entry with `push: true` |
| `vault` | | the `vault` module; required with a target agent |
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

It creates the Vault entity `simple-cd-agent-<id>` with the metadata `target`, its alias and a JWT role (Helm) or an AppRole (Compose).
For Helm it also creates the target agent's namespace, the target namespace and its release through the providers of that cluster.
For Compose it creates nothing on the VM.

| Output | Content |
|---|---|
| `config` | the target's entry for `targets` in the configuration |
| `helm_command` | Helm with `install = false`: the commands that install the target agent by hand |
| `vm_setup` | Compose: the commands for the VM, with the `role_id` filled in |
| `approle_role_id` | Compose: the AppRole `role_id` |

Removing a module block removes the target's identity and target agent; a running target agent loses access to its secret at once.

## Example

`deploy/terraform/examples/complete` holds a full configuration with a Helm target, a preview target, a Compose target, a push target and the simple-cd release.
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

## What stays outside Terraform

- **Secret values:** `vault kv put secret/simple-cd/targets/<id> ...` by people with the `simple-cd-admin` policy, see [Vault](vault.md#keys-of-a-target-secret).
- **AppRole secret-ids** of Compose target agents: `vault write -f -field=secret_id auth/simple-cd-approle/role/<id>/secret-id`, once per VM and again to rotate.
- **The VM side** of a Compose target: the Ansible role `compose_agent` or the `vm_setup` commands, see [Target agents](target-agents.md#compose-target-agent).

## State hygiene

- The state holds no secret values and no secret-ids, only names, accessors, the `role_id` and the configuration entries. Keep it that way: never pass secrets as module inputs.
- Whoever applies holds admin rights on simple-cd's objects in Vault, on the target clusters and on the configuration at once. Only platform admins apply; project teams open pull requests with their module block.
- Protect the state and the pipeline like the configuration repository.
- `terraform plan` shows changes made by hand to policies, mounts and roles.

### Vault paths the modules write

| Module | Paths |
|---|---|
| `vault` | `sys/policies/acl/simple-cd-*`, `sys/auth/simple-cd-kubernetes`, `sys/auth/simple-cd-approle`, `sys/auth/simple-cd-jwt-*`, `auth/simple-cd-kubernetes/config`, `auth/simple-cd-kubernetes/role/*`, `auth/simple-cd-jwt-*/config`, `identity/oidc/key/simple-cd`, `identity/oidc/role/simple-cd-agent` |
| `target` | `identity/entity` and `identity/entity-alias` (by id), `auth/simple-cd-jwt-<cluster>/role/<id>` or `auth/simple-cd-approle/role/<id>` |

Vault's entity endpoints work on ids, so no narrower policy can limit Terraform to simple-cd's entities.
