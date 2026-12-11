terraform {
  required_version = ">= 1.9"
  required_providers {
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = ">= 2.0"
    }
    keycloak = {
      source  = "keycloak/keycloak"
      version = ">= 5.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.9"
    }
  }
}

locals {
  name = coalesce(var.name, "simple-cd-project-${trim(replace(lower(var.project), "/[^a-z0-9]+/", "-"), "-")}")

  # The project fragment, as the server reads it. The server answers with the
  # SHA-256 of exactly these bytes once the content is active.
  fragment = yamlencode(merge(
    { project = var.project, targets = var.targets },
    var.registries != null ? { registries = var.registries } : {},
    var.push != null ? { push = var.push } : {},
  ))
  hash = sha256(local.fragment)

  # The same names and descriptions as core.Roles in the server; the
  # end-to-end test compares them with GET /api/admin/roles.
  lower      = lower(var.project)
  developer  = "project:${local.lower}:developer"
  maintainer = "project:${local.lower}:maintainer"
  target_roles = {
    for role, ids in { for t in var.targets : t.role => t.id... if try(t.role, null) != null } :
    role => "simple-cd: also needed to deploy to ${sort(ids)[0]}"
  }
  roles = merge(local.target_roles, {
    (local.developer)  = "simple-cd: deploy ${local.lower}"
    (local.maintainer) = "simple-cd: deploy ${local.lower}, take over locks, maintenance"
  })

  # One assignment per role and position in its list: the group ids may be
  # unknown until apply, the positions never are.
  grants = merge(var.deployers, {
    (local.developer)  = var.developers
    (local.maintainer) = var.maintainers
  })
  assignments = merge([
    for role, groups in local.grants : { for i, group in groups : "${role}#${i}" => { role = role, group = group } }
  ]...)
}

resource "kubernetes_config_map_v1" "fragment" {
  metadata {
    name      = local.name
    namespace = var.namespace
    labels    = { "simple-cd/config" = "project" }
  }
  data = { "project.yaml" = local.fragment }

  # The server writes its receipt into the annotations.
  lifecycle {
    ignore_changes = [metadata[0].annotations]
  }
}

# The server reads fragments every 10 seconds. kubernetes_manifest could wait
# for the receipt itself, but it fails every update with "inconsistent result"
# because the server changes an annotation of the object during the apply.
resource "time_sleep" "receipt" {
  create_duration = var.wait
  triggers        = { hash = local.hash }
  depends_on      = [kubernetes_config_map_v1.fragment]
}

# Fails the apply, and every later plan, with the server's reason while the
# fragment is not active. kubernetes_resource, because its object is unknown
# until the fragment is applied; the annotations of the kubernetes_config_map_v1
# data source would be null in a plan.
data "kubernetes_resource" "receipt" {
  api_version = "v1"
  kind        = "ConfigMap"
  metadata {
    name      = local.name
    namespace = var.namespace
  }
  depends_on = [time_sleep.receipt]

  lifecycle {
    postcondition {
      condition     = try(self.object.metadata.annotations["simple-cd/accepted"], "") == local.hash
      error_message = "simple-cd did not accept the fragment of ${var.project}: ${try(self.object.metadata.annotations["simple-cd/error"], "no receipt yet; is configFragments.enabled set and the server running? Apply again to check once more.")}"
    }
  }
}

# The Vault identity of a push target's executor Jobs. The chart creates it
# only for targets in its own values.
resource "kubernetes_service_account_v1" "push" {
  for_each = toset([for t in var.targets : t.id if try(t.push, false) || t.type == "ansible"])
  metadata {
    name      = each.key
    namespace = var.executor_namespace
  }
}

data "keycloak_openid_client" "server" {
  realm_id  = var.realm_id
  client_id = var.client_id
}

resource "keycloak_role" "this" {
  for_each    = local.roles
  realm_id    = var.realm_id
  client_id   = data.keycloak_openid_client.server.id
  name        = each.key
  description = each.value
}

resource "keycloak_group_roles" "this" {
  for_each = local.assignments
  realm_id = var.realm_id
  group_id = each.value.group
  role_ids = [keycloak_role.this[each.value.role].id]
  # Other roles of the group, from this module or from anyone else, stay.
  exhaustive = false
}
