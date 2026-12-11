output "client_id" {
  description = "For the chart's oidc.clientID."
  value       = keycloak_openid_client.server.client_id
}

output "mcp_client_id" {
  description = "For the chart's oidc.mcpClientID; empty without an MCP client."
  value       = var.mcp_client_id != null ? keycloak_openid_client.mcp[0].client_id : ""
}

output "client_secret" {
  description = "The server's client secret, for the key oidc_client_secret of the server's Vault secret. It is in the state."
  value       = keycloak_openid_client.server.client_secret
  sensitive   = true
}

output "roles" {
  description = "The client roles this module creates: name => description."
  value       = local.roles
}
