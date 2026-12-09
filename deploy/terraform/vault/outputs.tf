output "kv_mount" {
  value = var.kv_mount
}

output "prefix" {
  value = var.prefix
}

output "approle" {
  value = {
    path     = vault_auth_backend.approle.path
    accessor = vault_auth_backend.approle.accessor
  }
}

output "clusters" {
  value = { for name, m in vault_jwt_auth_backend.cluster : name => { path = m.path, accessor = m.accessor } }
}

output "kubernetes" {
  value = {
    path     = vault_auth_backend.kubernetes.path
    accessor = vault_auth_backend.kubernetes.accessor
  }
}

output "agent_policy" {
  value = vault_policy.this["agent"].name
}

output "server_values" {
  description = "Values for the vault block of the simple-cd chart; the address is the caller's."
  value = {
    auth_mount         = vault_auth_backend.kubernetes.path
    server_role        = vault_kubernetes_auth_backend_role.server.role_name
    executor_role      = vault_kubernetes_auth_backend_role.executor.role_name
    executor_namespace = var.executor_namespace
  }
}
