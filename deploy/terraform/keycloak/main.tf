terraform {
  required_version = ">= 1.9"
  required_providers {
    keycloak = {
      source  = "keycloak/keycloak"
      version = ">= 5.0"
    }
  }
}

locals {
  url = trimsuffix(var.url, "/")
  # The same names and descriptions as core.Roles in the server. Project and
  # target roles come from the module project.
  roles = {
    platform-admin = "simple-cd: everything in every project, audit log"
    viewer         = "simple-cd: read access only"
  }
}

resource "keycloak_openid_client" "server" {
  realm_id                        = var.realm_id
  client_id                       = var.client_id
  name                            = "simple-cd"
  access_type                     = "CONFIDENTIAL"
  standard_flow_enabled           = true
  direct_access_grants_enabled    = false
  valid_redirect_uris             = ["${local.url}/auth/callback"]
  valid_post_logout_redirect_uris = ["${local.url}/"]
  pkce_code_challenge_method      = "S256"
}

# simple-cd reads the roles from the ID token; Keycloak puts client roles
# only into the access token by default.
resource "keycloak_openid_user_client_role_protocol_mapper" "id_token" {
  realm_id                    = var.realm_id
  client_id                   = keycloak_openid_client.server.id
  name                        = "client roles in ID token"
  client_id_for_role_mappings = var.client_id
  claim_name                  = "resource_access.$${client_id}.roles"
  multivalued                 = true
  add_to_id_token             = true
  add_to_access_token         = true
  add_to_userinfo             = false
}

# Coding agents log in with their own public client and never see the
# server's client secret.
resource "keycloak_openid_client" "mcp" {
  count                        = var.mcp_client_id != null ? 1 : 0
  realm_id                     = var.realm_id
  client_id                    = var.mcp_client_id
  name                         = "simple-cd MCP clients"
  access_type                  = "PUBLIC"
  standard_flow_enabled        = true
  direct_access_grants_enabled = false
  valid_redirect_uris          = var.mcp_redirect_uris
  pkce_code_challenge_method   = "S256"
  full_scope_allowed           = true
}

resource "keycloak_role" "this" {
  for_each    = local.roles
  realm_id    = var.realm_id
  client_id   = keycloak_openid_client.server.id
  name        = each.key
  description = each.value
}

resource "keycloak_group_roles" "this" {
  for_each = merge([
    for role, groups in { platform-admin = var.platform_admins, viewer = var.viewers } :
    { for i, group in groups : "${role}#${i}" => { role = role, group = group } }
  ]...)
  realm_id   = var.realm_id
  group_id   = each.value.group
  role_ids   = [keycloak_role.this[each.value.role].id]
  exhaustive = false
}
