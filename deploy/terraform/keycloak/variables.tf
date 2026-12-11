variable "realm_id" {
  description = "The Keycloak realm that holds simple-cd's users."
  type        = string
}

variable "url" {
  description = "Public URL of simple-cd, for example https://cd.example.org."
  type        = string
}

variable "client_id" {
  description = "Client ID of the server's client, the chart's oidc.clientID."
  type        = string
  default     = "simple-cd"
}

variable "mcp_client_id" {
  description = "Client ID of the public client for MCP clients, the chart's oidc.mcpClientID. Null creates none."
  type        = string
  default     = "simple-cd-mcp"
}

variable "mcp_redirect_uris" {
  description = "Loopback redirect URIs of the MCP clients people use. The default fits Claude Code with --callback-port 8976."
  type        = list(string)
  default     = ["http://localhost:8976/callback", "http://127.0.0.1:8976/callback"]
}

variable "platform_admins" {
  description = "Ids of the Keycloak groups that get platform-admin."
  type        = list(string)
  default     = []
}

variable "viewers" {
  description = "Ids of the Keycloak groups that get viewer: log in and read, nothing else."
  type        = list(string)
  default     = []
}
