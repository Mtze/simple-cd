variable "vault" {
  description = "The outputs of the vault module. Null finds the mounts by the names that module gives them (simple-cd-approle, simple-cd-jwt-<cluster>, the policy simple-cd-agent), for a configuration without access to that module's state."
  type = object({
    kv_mount = string
    prefix   = string
    approle  = object({ path = string, accessor = string })
    clusters = map(object({ path = string, accessor = string }))
    # Read by the agent through its entity's policy, given to its JWT role or AppRole.
    agent_policy = string
  })
  default = null
}

variable "kv_mount" {
  description = "Without vault: the KV v2 mount of the vault module."
  type        = string
  default     = "secret"
}

variable "prefix" {
  description = "Without vault: the path prefix of the vault module."
  type        = string
  default     = "simple-cd"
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
  description = "Repository of the project, owner/name, for an entry in the configuration file. Leave it out for the module project, whose fragment names the project."
  type        = string
  default     = null
}

variable "type" {
  description = "helm, compose or ansible."
  type        = string

  validation {
    condition     = contains(["helm", "compose", "ansible"], var.type)
    error_message = "The type must be helm, compose or ansible."
  }
}

variable "agent" {
  description = "true runs the target through a target agent; false makes it a push target and creates nothing. Ansible targets are always push targets."
  type        = bool
  default     = true
}

variable "server" {
  description = "URL of the simple-cd server, as the agent reaches it."
  type        = string
  default     = null

  validation {
    condition     = var.server != null || !var.agent || var.type == "ansible"
    error_message = "A target with an agent needs server."
  }
}

variable "vault_address" {
  description = "Vault address, as the agent reaches it."
  type        = string
  default     = null

  validation {
    condition     = var.vault_address != null || !var.agent || var.type == "ansible"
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

# ---- fields of the target's configuration entry ----

variable "role" {
  description = "An extra Keycloak client role needed to deploy, by convention deploy:<id>."
  type        = string
  default     = null
}

variable "url" {
  description = "Where people open the environment; {pr} in the url of a preview target."
  type        = string
  default     = null

  validation {
    condition     = var.url == null || can(regex("^https?://[^/]+", var.url))
    error_message = "The url must be an http or https URL."
  }
  validation {
    condition     = var.url == null || var.previews || !strcontains(coalesce(var.url, "-"), "{pr}")
    error_message = "{pr} in url only works for preview targets."
  }
}

variable "lockable" {
  description = "People can lock the target."
  type        = bool
  default     = false

  validation {
    condition     = !(var.lockable && var.previews)
    error_message = "Preview targets cannot be lockable."
  }
}

variable "lock_duration" {
  description = "How long a lock lasts, for example 2h or 1d. Null means defaults.lockDuration."
  type        = string
  default     = null

  validation {
    condition     = var.lock_duration == null || can(regex("^([0-9]+d|([0-9]+(\\.[0-9]+)?(ms|s|m|h))+)$", var.lock_duration))
    error_message = "A duration is a Go duration (90s, 30m, 1h30m) or whole days (90d)."
  }
}

variable "job_timeout" {
  description = "How long one deployment may run. Null means defaults.jobTimeout."
  type        = string
  default     = null

  validation {
    condition     = var.job_timeout == null || can(regex("^([0-9]+d|([0-9]+(\\.[0-9]+)?(ms|s|m|h))+)$", var.job_timeout))
    error_message = "A duration is a Go duration (90s, 30m, 1h30m) or whole days (90d)."
  }
}

variable "preview_ttl" {
  description = "Previews: how long a preview lives. Null means defaults.previewTTL."
  type        = string
  default     = null

  validation {
    condition     = var.preview_ttl == null || can(regex("^([0-9]+d|([0-9]+(\\.[0-9]+)?(ms|s|m|h))+)$", var.preview_ttl))
    error_message = "A duration is a Go duration (90s, 30m, 1h30m) or whole days (90d)."
  }
  validation {
    condition     = var.preview_ttl == null || var.previews
    error_message = "preview_ttl needs previews = true."
  }
}

variable "auto_deploy" {
  description = "Deploy new artifacts on their own: from lists pr, branch or release; branches limits branch artifacts."
  type = object({
    from     = list(string)
    branches = optional(list(string), [])
  })
  default = null

  validation {
    condition     = var.auto_deploy == null || length(try(var.auto_deploy.from, [])) > 0 && length(setsubtract(try(var.auto_deploy.from, []), ["pr", "branch", "release"])) == 0
    error_message = "auto_deploy.from lists at least one of pr, branch and release."
  }
  validation {
    condition     = var.auto_deploy == null || length(try(var.auto_deploy.branches, [])) == 0 || contains(try(var.auto_deploy.from, []), "branch")
    error_message = "auto_deploy.branches needs branch in from."
  }
}

variable "mcp" {
  description = "false keeps coding agents from changing the target through MCP."
  type        = bool
  default     = true
}

variable "release" {
  description = "Helm: the release name. Null means the repository name."
  type        = string
  default     = null

  validation {
    condition     = var.release == null || can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.release))
    error_message = "The release must be a valid Kubernetes name."
  }
}

variable "values" {
  description = "Helm: inline values, never secrets. Secret values are the key values of the target's Vault secret."
  type        = any
  default     = null
}

variable "host" {
  description = "Compose push targets: the host the executor reaches over SSH."
  type        = string
  default     = null

  validation {
    condition     = (var.host != null) == (var.type == "compose" && !var.agent)
    error_message = "A Compose push target needs host, every other target none."
  }
}

variable "ansible" {
  description = "Ansible: where the playbook comes from. source is repo or a Git URL; a Git URL needs ref and playbook."
  type = object({
    source    = string
    inventory = string
    ref       = optional(string)
    playbook  = optional(string)
  })
  default = null

  validation {
    condition     = (var.ansible != null) == (var.type == "ansible")
    error_message = "An Ansible target needs the ansible block, every other target none."
  }
  validation {
    condition     = var.ansible == null || try(var.ansible.source, "") == "repo" || try(var.ansible.ref, null) != null && try(var.ansible.playbook, null) != null
    error_message = "An external ansible.source needs ref and playbook."
  }
}

variable "config" {
  description = "More fields of the target's configuration entry, for fields this module does not know yet. Merged last."
  type        = any
  default     = {}
}
