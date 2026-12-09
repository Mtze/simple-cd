terraform {
  required_version = ">= 1.9"
  required_providers {
    vault = {
      source  = "hashicorp/vault"
      version = ">= 4.0"
    }
  }
}

locals {
  policy_vars = {
    mount  = var.kv_mount
    prefix = var.prefix
    k8s    = vault_auth_backend.kubernetes.accessor
  }
}

resource "vault_policy" "this" {
  for_each = toset(["server", "executor", "agent", "admin"])
  name     = "simple-cd-${each.key}"
  policy   = templatefile("${path.module}/policies/${each.key}.hcl", local.policy_vars)
}

resource "vault_auth_backend" "kubernetes" {
  type = "kubernetes"
  path = "simple-cd-kubernetes"
}

resource "vault_kubernetes_auth_backend_config" "this" {
  backend            = vault_auth_backend.kubernetes.path
  kubernetes_host    = var.kubernetes_host
  kubernetes_ca_cert = var.kubernetes_ca_cert == null ? null : trimspace(var.kubernetes_ca_cert)
  # A Vault outside the cluster has no local CA and service account token to fall back on.
  disable_local_ca_jwt = var.kubernetes_ca_cert != null
}

resource "vault_kubernetes_auth_backend_role" "server" {
  backend                          = vault_auth_backend.kubernetes.path
  role_name                        = "simple-cd-server"
  bound_service_account_names      = [var.server_service_account]
  bound_service_account_namespaces = [var.server_namespace]
  token_policies                   = [vault_policy.this["server"].name]
  token_ttl                        = 900
}

# Every service account in the executor namespace may log in; the policy template
# limits each one to the target named like it.
resource "vault_kubernetes_auth_backend_role" "executor" {
  backend                          = vault_auth_backend.kubernetes.path
  role_name                        = "simple-cd-executor"
  bound_service_account_names      = ["*"]
  bound_service_account_namespaces = [var.executor_namespace]
  token_policies                   = [vault_policy.this["executor"].name]
  token_ttl                        = 900
}

resource "vault_auth_backend" "approle" {
  type = "approle"
  path = "simple-cd-approle"
}

resource "vault_jwt_auth_backend" "cluster" {
  for_each = var.clusters
  path     = "simple-cd-jwt-${each.key}"
  # Vault stores the keys trimmed; untrimmed input shows a change on every plan.
  jwt_validation_pubkeys = each.value.pubkeys == null ? null : [for k in each.value.pubkeys : trimspace(k)]
  jwks_url               = each.value.jwks_url
  bound_issuer           = each.value.issuer
}

# Never write identity/oidc/config: its issuer applies to every role on this Vault.
resource "vault_identity_oidc_key" "this" {
  name               = "simple-cd"
  allowed_client_ids = ["simple-cd-server"]
}

resource "vault_identity_oidc_role" "agent" {
  name      = "simple-cd-agent"
  key       = vault_identity_oidc_key.this.name
  client_id = "simple-cd-server"
  ttl       = 900
  template  = "{\"simple_cd_target\": {{identity.entity.metadata.target}}}"
}
