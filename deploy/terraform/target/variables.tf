variable "vault" {
  description = "The outputs of the vault module. Not needed for push targets."
  type = object({
    kv_mount = string
    prefix   = string
    approle  = object({ path = string, accessor = string })
    clusters = map(object({ path = string, accessor = string }))
    # Read by the agent through its entity's policy, given to its JWT role or AppRole.
    agent_policy = string
  })
  default = null

  validation {
    condition     = var.vault != null || !var.agent
    error_message = "A target with an agent needs vault."
  }
}

variable "id" {
  description = "Target id."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.id))
    error_message = "The id must be a DNS label: lowercase letters, digits and hyphens, at most 63 characters."
  }
}

variable "project" {
  description = "Repository of the project, owner/name."
  type        = string
}

variable "type" {
  description = "helm or compose."
  type        = string

  validation {
    condition     = contains(["helm", "compose"], var.type)
    error_message = "The type must be helm or compose."
  }
}

variable "agent" {
  description = "true runs the target through a target agent; false makes it a push target and creates nothing."
  type        = bool
  default     = true
}

variable "server" {
  description = "URL of the simple-cd server, as the agent reaches it."
  type        = string
  default     = null

  validation {
    condition     = var.server != null || !var.agent
    error_message = "A target with an agent needs server."
  }
}

variable "vault_address" {
  description = "Vault address, as the agent reaches it."
  type        = string
  default     = null

  validation {
    condition     = var.vault_address != null || !var.agent
    error_message = "A target with an agent needs vault_address."
  }
}

variable "cluster" {
  description = "Helm: name of the cluster in the vault module's clusters."
  type        = string
  default     = null

  validation {
    condition     = var.cluster != null || var.type != "helm" || !var.agent
    error_message = "A Helm target with an agent needs cluster."
  }

  validation {
    condition     = var.cluster == null || var.vault == null || contains(keys(try(var.vault.clusters, {})), coalesce(var.cluster, "-"))
    error_message = "The cluster is not in the vault module's clusters."
  }
}

variable "namespace" {
  description = "Helm: the target namespace. Not with previews."
  type        = string
  default     = null

  validation {
    condition     = var.type != "helm" || (var.namespace == null) == var.previews
    error_message = "A Helm target needs namespace, a preview target none."
  }
}

variable "previews" {
  description = "Helm: a preview target, whose agent creates a namespace per pull request."
  type        = bool
  default     = false

  validation {
    condition     = !var.previews || var.type == "helm"
    error_message = "Only Helm targets have previews."
  }
}

variable "create_namespace" {
  description = "Helm: create the target namespace with its Pod Security labels. false leaves it to someone else, for example a Rancher project."
  type        = bool
  default     = true
}

variable "install" {
  description = "Helm: install the agent in the cluster. false creates nothing there and returns helm_command instead."
  type        = bool
  default     = true
}

variable "registries" {
  description = "Registries the agent may pull from."
  type        = list(string)
  default     = []
}

variable "approle_cidrs" {
  description = "Compose: bind the AppRole secret-id and tokens to these CIDRs. Only for VMs that Vault sees directly, without a proxy or NAT in between."
  type        = list(string)
  default     = []
}

variable "dir" {
  description = "Compose: the target directory on the VM. Null means /opt/simple-cd/<id>."
  type        = string
  default     = null
}

variable "chart" {
  description = "Helm: the agent chart."
  type        = string
  default     = "oci://ghcr.io/mtze/charts/simple-cd-agent"
}

variable "chart_version" {
  description = "Helm: version of the agent chart."
  type        = string
  default     = "0.1.0"
}

variable "image" {
  description = "Image of the agent, without the tag."
  type        = string
  default     = "ghcr.io/mtze/simple-cd-executor"
}

variable "image_tag" {
  description = "Tag of the agent image. Null means chart_version."
  type        = string
  default     = null
}

variable "pod_security" {
  description = "Helm: Pod Security level enforced in the target namespace, or in the preview namespaces."
  type        = string
  default     = "baseline"
}

variable "chart_values" {
  description = "Helm: more agent chart values, for example imagePullSecrets. Merged last, top-level keys replace the module's."
  type        = any
  default     = {}
}

variable "config" {
  description = "More fields of the target's configuration entry: lockable, role, url, autoDeploy, jobTimeout and so on."
  type        = any
  default     = {}
}
