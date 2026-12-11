# A complete setup of one simple-cd instance: the Vault part and the Keycloak
# clients once, four targets, and the simple-cd release whose configuration
# lists them. Secret values and AppRole secret-ids stay outside Terraform, see
# docs/plans/vault-secrets.md.
#
# Projects with their own Terraform configuration add themselves as project
# fragments instead, see examples/project; the release turns them on below.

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

variable "simple_cd_cluster_ca" {
  description = "PEM CA of the cluster that runs simple-cd."
  type        = string
}

variable "aet_dev_pubkeys" {
  description = "Service account signing keys of aet-dev as PEM, from: kubectl get --raw /openid/v1/jwks | simple-cd vault jwt-config"
  type        = list(string)
}

locals {
  server        = "https://cd.example.org"
  vault_address = "https://vault.example.org"
}

provider "vault" {
  address = local.vault_address
}

# Credentials come from the environment (KEYCLOAK_CLIENT_ID, KEYCLOAK_CLIENT_SECRET).
provider "keycloak" {
  url = "https://keycloak.example.org"
}

# The cluster that runs simple-cd.
provider "helm" {
  kubernetes = {
    config_path    = "~/.kube/config"
    config_context = "simple-cd"
  }
}

# A cluster with target agents.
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

module "vault" {
  source             = "../../vault"
  kubernetes_host    = "https://k8s.example.org:6443"
  kubernetes_ca_cert = var.simple_cd_cluster_ca
  # jwks_url instead of pubkeys works where Vault reaches the cluster.
  clusters = { aet-dev = { pubkeys = var.aet_dev_pubkeys } }
}

# Both Keycloak clients and the roles platform-admin and viewer. The roles of
# the projects in the configuration file below come from the Admin page
# (Roles > Download Keycloak import); the module project creates its own.
# Put the client secret into Vault once:
#   terraform output -raw oidc_client_secret | vault kv patch secret/simple-cd/server oidc_client_secret=-
module "keycloak" {
  source   = "../../keycloak"
  realm_id = "main"
  url      = local.server
}

output "oidc_client_secret" {
  value     = module.keycloak.client_secret
  sensitive = true
}

module "app_test" {
  source        = "../../target"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault         = module.vault
  server        = local.server
  vault_address = local.vault_address
  id            = "app-test"
  project       = "example/app"
  type          = "helm"
  cluster       = "aet-dev"
  namespace     = "app"
  registries    = ["ghcr.io/example"]
  chart_values  = { imagePullSecrets = [{ name = "ghcr" }] }
  config        = { lockable = true, url = "https://app.test.example.org" }
}

module "app_preview" {
  source        = "../../target"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault         = module.vault
  server        = local.server
  vault_address = local.vault_address
  id            = "app-preview"
  project       = "example/app"
  type          = "helm"
  cluster       = "aet-dev"
  previews      = true
  registries    = ["ghcr.io/example"]
  config        = { url = "https://pr-{pr}.app.example.org", autoDeploy = { from = ["pr"] } }
}

# Prints the VM commands: terraform output -raw prompt_dev_vm_setup
module "prompt_dev" {
  source        = "../../target"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault         = module.vault
  server        = local.server
  vault_address = local.vault_address
  id            = "prompt-dev"
  project       = "prompt-edu/prompt"
  type          = "compose"
  registries    = ["ghcr.io/prompt-edu/prompt", "docker.io/library/postgres"]
}

# A push target: the executor Job reads its kubeconfig from Vault, nothing is created.
module "legacy" {
  source    = "../../target"
  providers = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  id        = "legacy"
  project   = "example/legacy"
  type      = "helm"
  agent     = false
  namespace = "legacy"
}

resource "helm_release" "simple_cd" {
  name             = "simple-cd"
  chart            = "oci://ghcr.io/mtze/charts/simple-cd"
  namespace        = "simple-cd"
  create_namespace = true
  values = [yamlencode({
    vault = {
      address   = local.vault_address
      authMount = module.vault.server_values.auth_mount
      role      = module.vault.server_values.executor_role
      kvMount   = module.vault.kv_mount
      prefix    = module.vault.prefix
    }
    oidc = {
      issuer      = "https://keycloak.example.org/realms/main"
      clientID    = module.keycloak.client_id
      mcpClientID = module.keycloak.mcp_client_id
    }
    # Projects with their own configuration, see examples/project.
    configFragments = { enabled = true }
    config = {
      defaults = { registries = ["ghcr.io/example/"] }
      # The push target needs this; executor Jobs then run in the server's cluster.
      projects = { "example/legacy" = { push = true } }
      targets = [
        module.app_test.config,
        module.app_preview.config,
        module.prompt_dev.config,
        module.legacy.config,
      ]
    }
  })]
}

output "prompt_dev_vm_setup" {
  value = module.prompt_dev.vm_setup
}
