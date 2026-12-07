# Vault and the target agents of the end-to-end cluster, set up with the
# modules in deploy/terraform as an admin would. up.sh runs it with a local
# state; the cluster is thrown away anyway.

terraform {
  required_version = ">= 1.9"
  required_providers {
    vault      = { source = "hashicorp/vault", version = ">= 4.0" }
    kubernetes = { source = "hashicorp/kubernetes", version = ">= 2.0" }
    helm       = { source = "hashicorp/helm", version = ">= 3.0" }
  }
}

variable "image_tag" { type = string }
variable "sa_pubkey" { type = string }       # the cluster's service account signing key
variable "push_kubeconfig" { type = string } # kubeconfig of the push target e2e-test
variable "github_private_key" { type = string }
variable "kubernetes_ca_cert" { type = string }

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

module "vault" {
  source          = "../../deploy/terraform/vault"
  kubernetes_host = "https://kubernetes.default.svc"
  # With a CA the module treats Vault as outside the cluster: no local token
  # for the TokenReview API, so the chart's vault.tokenReview is tested too.
  kubernetes_ca_cert = var.kubernetes_ca_cert
  clusters = {
    kind = { pubkeys = [var.sa_pubkey], issuer = "https://kubernetes.default.svc.cluster.local" }
  }
}

locals {
  agent = {
    vault         = module.vault
    cluster       = "kind"
    server        = "http://simple-cd.simple-cd.svc"
    vault_address = "http://vault.simple-cd.svc:8200"
    registries    = ["kind-registry:5000/e2e/"]
    chart         = "${path.module}/../../deploy/helm/simple-cd-agent"
    image         = "kind-registry:5000/simple-cd-executor"
    chart_values  = { extraEnv = [{ name = "SIMPLECD_REGISTRY_PLAIN_HTTP", value = "kind-registry:5000" }] }
  }
}

module "e2e_agent" {
  source        = "../../deploy/terraform/target"
  id            = "e2e-agent"
  project       = "example/demo"
  type          = "helm"
  namespace     = "e2e-agent-app"
  vault         = local.agent.vault
  cluster       = local.agent.cluster
  server        = local.agent.server
  vault_address = local.agent.vault_address
  registries    = local.agent.registries
  chart         = local.agent.chart
  image         = local.agent.image
  image_tag     = var.image_tag
  chart_values  = local.agent.chart_values
}

module "e2e_previews" {
  source        = "../../deploy/terraform/target"
  id            = "e2e-previews"
  project       = "example/demo"
  type          = "helm"
  previews      = true
  vault         = local.agent.vault
  cluster       = local.agent.cluster
  server        = local.agent.server
  vault_address = local.agent.vault_address
  registries    = local.agent.registries
  chart         = local.agent.chart
  image         = local.agent.image
  image_tag     = var.image_tag
  chart_values  = local.agent.chart_values
}

# A Compose target agent; up.sh runs it as a container next to kind.
module "e2e_compose" {
  source        = "../../deploy/terraform/target"
  id            = "e2e-compose"
  project       = "example/demo"
  type          = "compose"
  vault         = local.agent.vault
  server        = local.agent.server
  vault_address = local.agent.vault_address
  registries    = local.agent.registries
}

resource "vault_approle_auth_backend_role_secret_id" "e2e_compose" {
  backend    = module.vault.approle.path
  role_name  = "e2e-compose"
  depends_on = [module.e2e_compose]
}

output "compose_approle" {
  value     = "role_id=${module.e2e_compose.approle_role_id}\nsecret_id=${vault_approle_auth_backend_role_secret_id.e2e_compose.secret_id}\n"
  sensitive = true
}

resource "vault_kv_secret_v2" "e2e_test" {
  mount = module.vault.kv_mount
  name  = "${module.vault.prefix}/targets/e2e-test"
  data_json = jsonencode({
    kubeconfig = var.push_kubeconfig
    values     = "greeting: hello from vault"
  })
}

resource "vault_kv_secret_v2" "e2e_agent" {
  mount     = module.vault.kv_mount
  name      = "${module.vault.prefix}/targets/e2e-agent"
  data_json = jsonencode({ values = "greeting: hello from the agent" })
}

# The server's own secrets; the chart has no Kubernetes Secret.
resource "vault_kv_secret_v2" "server" {
  mount = module.vault.kv_mount
  name  = "${module.vault.prefix}/server"
  data_json = jsonencode({
    database_url          = "postgres://simplecd:simplecd@postgres:5432/simplecd?sslmode=disable"
    oidc_client_secret    = "dev-secret"
    github_private_key    = var.github_private_key
    github_webhook_secret = "e2e-webhook-secret"
  })
}
