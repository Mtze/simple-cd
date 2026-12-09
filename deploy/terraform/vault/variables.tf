variable "kv_mount" {
  description = "Path of an existing KV v2 mount; the module does not create it."
  type        = string
  default     = "secret"
}

variable "prefix" {
  description = "Path below the KV mount that holds simple-cd's secrets."
  type        = string
  default     = "simple-cd"
}

variable "kubernetes_host" {
  description = "API server URL of the cluster that runs simple-cd, for its Kubernetes auth mount."
  type        = string
}

variable "kubernetes_ca_cert" {
  description = "PEM CA of that cluster. Null when Vault runs inside the cluster and uses its local CA and token."
  type        = string
  default     = null
}

variable "server_namespace" {
  description = "Namespace of the simple-cd server."
  type        = string
  default     = "simple-cd"
}

variable "server_service_account" {
  description = "Service account of the simple-cd server."
  type        = string
  default     = "simple-cd"
}

variable "executor_namespace" {
  description = "Namespace of the executor Jobs."
  type        = string
  default     = "simple-cd-executors"
}

variable "clusters" {
  description = "Clusters with target agents: name => the service account signing keys as PEM (pubkeys) or a jwks_url, and the issuer."
  type = map(object({
    pubkeys  = optional(list(string))
    jwks_url = optional(string)
    issuer   = optional(string)
  }))
  default = {}

  validation {
    condition     = alltrue([for c in values(var.clusters) : (c.pubkeys == null) != (c.jwks_url == null)])
    error_message = "Each cluster needs either pubkeys or jwks_url, not both."
  }
}
