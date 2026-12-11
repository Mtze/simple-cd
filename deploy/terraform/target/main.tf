terraform {
  required_version = ">= 1.9"
  required_providers {
    vault = {
      source  = "hashicorp/vault"
      version = ">= 4.0"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = ">= 2.0"
    }
    helm = {
      source  = "hashicorp/helm"
      version = ">= 2.0"
    }
  }
}

locals {
  agent   = var.agent && var.type != "ansible"
  helm    = local.agent && var.type == "helm"
  compose = local.agent && var.type == "compose"
  install = local.helm && var.install

  agent_namespace = "simple-cd-agent-${var.id}"
  subject         = "system:serviceaccount:${local.agent_namespace}:simple-cd-agent"
  default_dir     = "/opt/simple-cd/${var.id}"
  dir             = coalesce(var.dir, local.default_dir)
  image_tag       = coalesce(var.image_tag, var.chart_version)

  # Without the vault module's outputs the mounts are found by the names that
  # module gives them, so a project's configuration needs no other state.
  lookup    = local.agent && var.vault == null
  auth_path = local.helm ? "simple-cd-jwt-${coalesce(var.cluster, "-")}" : "simple-cd-approle"
  given     = local.lookup || !local.agent ? null : local.helm ? var.vault.clusters[var.cluster] : var.vault.approle
  auth = !local.agent ? null : {
    path     = local.lookup ? data.vault_auth_backend.agent[0].path : local.given.path
    accessor = local.lookup ? data.vault_auth_backend.agent[0].accessor : local.given.accessor
  }
  agent_policy = try(var.vault.agent_policy, "simple-cd-agent")
  kv_mount     = try(var.vault.kv_mount, var.kv_mount)
  prefix       = try(var.vault.prefix, var.prefix)

  chart_values = merge({
    targetNamespace    = var.namespace
    previews           = var.previews
    previewPodSecurity = var.pod_security
    server             = var.server
    vault = {
      address = var.vault_address
      auth    = local.helm ? "jwt:${local.auth.path}/${var.id}" : null
      kvMount = local.kv_mount
      prefix  = local.prefix
    }
    registries = var.registries
    image = {
      repository = var.image
      tag        = local.image_tag
    }
  }, var.chart_values)
}

data "vault_auth_backend" "agent" {
  count = local.lookup ? 1 : 0
  path  = local.auth_path
}

resource "vault_identity_entity" "agent" {
  count    = local.agent ? 1 : 0
  name     = "simple-cd-agent-${var.id}"
  metadata = { target = var.id }
}

resource "vault_jwt_auth_backend_role" "agent" {
  count           = local.helm ? 1 : 0
  backend         = local.auth.path
  role_name       = var.id
  role_type       = "jwt"
  user_claim      = "sub"
  bound_subject   = local.subject
  bound_audiences = ["vault"]
  token_policies  = [local.agent_policy]
  token_ttl       = 900
}

# Terraform issues no secret-id: unwrapped it would land in the state, wrapped it
# would be issued anew on every apply.
resource "vault_approle_auth_backend_role" "agent" {
  count                 = local.compose ? 1 : 0
  backend               = local.auth.path
  role_name             = var.id
  token_policies        = [local.agent_policy]
  token_ttl             = 900
  secret_id_bound_cidrs = var.approle_cidrs
  token_bound_cidrs     = var.approle_cidrs
}

resource "vault_identity_entity_alias" "agent" {
  count          = local.agent ? 1 : 0
  name           = local.helm ? local.subject : vault_approle_auth_backend_role.agent[0].role_id
  mount_accessor = local.auth.accessor
  canonical_id   = vault_identity_entity.agent[0].id
}

resource "kubernetes_namespace_v1" "agent" {
  count = local.install ? 1 : 0
  metadata {
    name   = local.agent_namespace
    labels = { "pod-security.kubernetes.io/enforce" = "restricted" }
  }
}

resource "kubernetes_namespace_v1" "target" {
  count = local.install && !var.previews && var.create_namespace ? 1 : 0
  metadata {
    name = var.namespace
    labels = {
      "pod-security.kubernetes.io/enforce" = var.pod_security
      "pod-security.kubernetes.io/warn"    = "restricted"
      "pod-security.kubernetes.io/audit"   = "restricted"
    }
  }
}

resource "helm_release" "agent" {
  count     = local.install ? 1 : 0
  name      = "simple-cd-agent"
  chart     = var.chart
  version   = var.chart_version
  namespace = kubernetes_namespace_v1.agent[0].metadata[0].name
  values    = [yamlencode(local.chart_values)]

  depends_on = [
    kubernetes_namespace_v1.target,
    vault_jwt_auth_backend_role.agent,
    vault_identity_entity_alias.agent,
  ]
}
