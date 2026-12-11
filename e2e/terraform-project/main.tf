# One project's own Terraform configuration with its own state, as an
# operations team writes it per project: a Keycloak group, the targets, and
# the project in simple-cd as a project fragment. up.sh applies it after
# simple-cd runs, because the module project waits for the server's receipt.

terraform {
  required_version = ">= 1.9"
  required_providers {
    vault      = { source = "hashicorp/vault", version = ">= 4.0" }
    kubernetes = { source = "hashicorp/kubernetes", version = ">= 2.0" }
    helm       = { source = "hashicorp/helm", version = ">= 3.0" }
    keycloak   = { source = "keycloak/keycloak", version = ">= 5.0" }
  }
}

provider "vault" {
  address = "http://127.0.0.1:18083"
  token   = "root"
}

provider "kubernetes" {
  config_path    = "~/.kube/config"
  config_context = "kind-simple-cd-e2e"
}

provider "helm" {
  kubernetes = {
    config_path    = "~/.kube/config"
    config_context = "kind-simple-cd-e2e"
  }
}

provider "keycloak" {
  url       = "http://127.0.0.1:18081"
  client_id = "admin-cli"
  username  = "admin"
  password  = "admin"
}

locals {
  realm = "simple-cd"
}

resource "keycloak_group" "developers" {
  realm_id = local.realm
  name     = "fragment-developers"
}

# Without the vault input: the module finds the AppRole mount that
# e2e/terraform created by its name. No agent runs for this target.
module "compose" {
  source        = "../../deploy/terraform/target"
  id            = "e2e-fragment"
  type          = "compose"
  server        = "http://simple-cd.simple-cd.svc"
  vault_address = "http://vault.simple-cd.svc:8200"
  role          = "deploy:e2e-fragment"
  lockable      = true
  lock_duration = "2h"
  job_timeout   = "5m"
  url           = "https://fragment.example.org"
}

# A push target: the module project creates its service account.
module "ansible" {
  source  = "../../deploy/terraform/target"
  id      = "e2e-fragment-ansible"
  type    = "ansible"
  ansible = { source = "repo", inventory = "inventory/e2e" }
}

module "project" {
  source     = "../../deploy/terraform/project"
  project    = "Example/Fragment" # the roles are lower case all the same
  registries = ["kind-registry:5000/e2e/"]
  targets    = [module.compose.config, module.ansible.config]
  realm_id   = local.realm
  developers = [keycloak_group.developers.id]
  deployers  = { "deploy:e2e-fragment" = [keycloak_group.developers.id] }
}

# The instance module, with client ids of its own: the server of this
# cluster logs in with the clients of the realm import.
module "keycloak" {
  source        = "../../deploy/terraform/keycloak"
  realm_id      = local.realm
  url           = "http://127.0.0.1:18080"
  client_id     = "simple-cd-terraform"
  mcp_client_id = "simple-cd-terraform-mcp"
}

output "roles" {
  value = merge(module.project.roles, module.keycloak.roles)
}

output "fragment" {
  value = module.project.fragment
}
