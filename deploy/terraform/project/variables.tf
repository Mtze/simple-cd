variable "project" {
  description = "Repository of the project, owner/name."
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.project))
    error_message = "The project must be owner/repo."
  }
}

variable "targets" {
  description = "The config outputs of this project's target modules."
  type        = any
  default     = []
}

variable "registries" {
  description = "Allowed registry prefixes for the project's images and charts. Null means defaults.registries."
  type        = list(string)
  default     = null
}

variable "push" {
  description = "true allows push targets in this project, false forbids them. Null means defaults.push."
  type        = bool
  default     = null
}

variable "namespace" {
  description = "The namespace of simple-cd, where the server reads project fragments."
  type        = string
  default     = "simple-cd"
}

variable "name" {
  description = "Name of the ConfigMap. Null means simple-cd-project-<owner>-<repo>."
  type        = string
  default     = null
}

variable "executor_namespace" {
  description = "Where executor Jobs run; push targets get their service account there."
  type        = string
  default     = "simple-cd-executors"
}

variable "wait" {
  description = "How long apply waits after a change before it checks the server's receipt. The server reads fragments every 10 seconds."
  type        = string
  default     = "15s"
}

variable "realm_id" {
  description = "The Keycloak realm of simple-cd."
  type        = string
}

variable "client_id" {
  description = "Client ID of simple-cd's Keycloak client, which holds the roles."
  type        = string
  default     = "simple-cd"
}

variable "developers" {
  description = "Ids of the Keycloak groups that get project:<owner>/<repo>:developer."
  type        = list(string)
  default     = []
}

variable "maintainers" {
  description = "Ids of the Keycloak groups that get project:<owner>/<repo>:maintainer."
  type        = list(string)
  default     = []
}

variable "deployers" {
  description = "Target role => ids of the Keycloak groups that get it, for targets with a role."
  type        = map(list(string))
  default     = {}

  validation {
    condition     = length(setsubtract(keys(var.deployers), [for t in var.targets : try(t.role, null) if try(t.role, null) != null])) == 0
    error_message = "Every key of deployers must be the role of one of the targets."
  }
}
