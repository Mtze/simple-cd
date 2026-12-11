# One project's own configuration, with its own state: what the project needs
# around simple-cd (here a namespace and Keycloak groups), its targets, and
# the project in simple-cd as a project fragment. The instance (Vault mounts,
# Keycloak clients, the server's release) is examples/complete; this
# configuration reads nothing from that state.

terraform {
  required_version = ">= 1.9"
  required_providers {
    vault = {
      source = "hashicorp/vault"
    }
    kubernetes = {
      source = "hashicorp/kubernetes"
    }
    helm = {
      source  = "hashicorp/helm"
      version = ">= 3.0"
    }
    keycloak = {
      source  = "keycloak/keycloak"
      version = ">= 5.0"
    }
  }
}

locals {
  server        = "https://cd.example.org"
  vault_address = "https://vault.example.org"
  realm         = "main"
}

provider "vault" {
  address = local.vault_address
}

# Credentials come from the environment (KEYCLOAK_CLIENT_ID, KEYCLOAK_CLIENT_SECRET).
provider "keycloak" {
  url = "https://keycloak.example.org"
}

# The cluster that runs simple-cd: the project fragment lives there.
provider "kubernetes" {
  config_path    = "~/.kube/config"
  config_context = "simple-cd"
}

# The cluster the project deploys to.
provider "kubernetes" {
  alias          = "aet_dev"
  config_path    = "~/.kube/config"
  config_context = "aet-dev"
}

provider "helm" {
  alias = "aet_dev"
  kubernetes = {
    config_path    = "~/.kube/config"
    config_context = "aet-dev"
  }
}

# ---- what the project needs besides simple-cd ----

resource "keycloak_group" "developers" {
  realm_id = local.realm
  name     = "app-developers"
}

resource "keycloak_group" "maintainers" {
  realm_id = local.realm
  name     = "app-maintainers"
}

# ---- the targets ----

# A Helm target with an agent. Without the vault input the module finds the
# mount simple-cd-jwt-aet-dev by its name.
module "app_test" {
  source        = "../../target"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  id            = "app-test"
  type          = "helm"
  cluster       = "aet-dev"
  namespace     = "app-test"
  server        = local.server
  vault_address = local.vault_address
  registries    = ["ghcr.io/example"]
  lockable      = true
  auto_deploy   = { from = ["branch"], branches = ["main"] }
  url           = "https://app-test.example.org"
}

# A Compose target on a VM; only maintainers deploy there.
# The VM commands: terraform output -raw app_prod_vm_setup
module "app_prod" {
  source        = "../../target"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  id            = "app-prod"
  type          = "compose"
  server        = local.server
  vault_address = local.vault_address
  registries    = ["ghcr.io/example"]
  role          = "deploy:app-prod"
  job_timeout   = "10m"
  mcp           = false
}

# ---- the project in simple-cd ----

module "project" {
  source      = "../../project"
  project     = "example/app"
  registries  = ["ghcr.io/example/"]
  targets     = [module.app_test.config, module.app_prod.config]
  realm_id    = local.realm
  developers  = [keycloak_group.developers.id]
  maintainers = [keycloak_group.maintainers.id]
  deployers   = { "deploy:app-prod" = [keycloak_group.maintainers.id] }
}

output "app_prod_vm_setup" {
  value = module.app_prod.vm_setup
}

# For CI: terraform output -raw fragment > project.yaml && simple-cd validate config.yaml project.yaml
output "fragment" {
  value = module.project.fragment
}
