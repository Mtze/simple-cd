output "config" {
  description = "The target's entry: for targets in simple-cd's configuration file, or for the module project."
  value = merge(
    { id = var.id, type = var.type },
    var.project != null ? { project = var.project } : {},
    var.type == "ansible" ? {} : local.agent ? { agent = true } : { push = true },
    var.type == "helm" && !var.previews ? { namespace = var.namespace } : {},
    var.previews ? { preview = true } : {},
    var.dir != null && var.dir != local.default_dir ? { dir = var.dir } : {},
    var.role != null ? { role = var.role } : {},
    var.url != null ? { url = var.url } : {},
    var.lockable ? { lockable = true } : {},
    var.lock_duration != null ? { lockDuration = var.lock_duration } : {},
    var.job_timeout != null ? { jobTimeout = var.job_timeout } : {},
    var.preview_ttl != null ? { previewTTL = var.preview_ttl } : {},
    var.auto_deploy != null ? { autoDeploy = merge(
      { from = var.auto_deploy.from },
      length(var.auto_deploy.branches) > 0 ? { branches = var.auto_deploy.branches } : {},
    ) } : {},
    var.mcp ? {} : { mcp = false },
    var.release != null ? { release = var.release } : {},
    var.values != null ? { values = var.values } : {},
    var.host != null ? { host = var.host } : {},
    var.ansible != null ? { ansible = { for k, v in var.ansible : k => v if v != null } } : {},
    var.config,
  )
}

output "helm_command" {
  description = "Helm with install = false: the commands that install the agent by hand."
  value = local.helm && !var.install ? join("\n", compact([
    "kubectl create namespace ${local.agent_namespace}",
    "kubectl label namespace ${local.agent_namespace} pod-security.kubernetes.io/enforce=restricted",
    !var.previews && var.create_namespace ? "kubectl create namespace ${var.namespace}" : "",
    !var.previews && var.create_namespace ? join(" \\\n  ", [
      "kubectl label namespace ${var.namespace} pod-security.kubernetes.io/enforce=${var.pod_security}",
      "pod-security.kubernetes.io/warn=restricted pod-security.kubernetes.io/audit=restricted",
    ]) : "",
    "helm upgrade --install simple-cd-agent ${var.chart} --version ${var.chart_version} \\",
    "  --namespace ${local.agent_namespace} --values - <<'EOF'",
    trimspace(yamlencode(local.chart_values)),
    "EOF",
  ])) : null
}

output "vm_setup" {
  description = "Compose: the commands that set up the agent on the VM."
  value = local.compose ? join("\n", [
    "install -d -m 0750 ${local.dir}",
    "install -m 0600 /dev/null /etc/simple-cd-agent-${var.id}.approle",
    "# Get the secret-id as a Vault admin, with -wrap-ttl=10m when it travels through a chat or a ticket:",
    "#   vault write -f -field=secret_id auth/${local.auth.path}/role/${var.id}/secret-id",
    "# and put role_id and secret_id into /etc/simple-cd-agent-${var.id}.approle as two lines:",
    "#   role_id=${vault_approle_auth_backend_role.agent[0].role_id}",
    "#   secret_id=<the secret-id>",
    "# Leave out the /root/.docker/config.json mount when all images are public.",
    join(" \\\n  ", compact([
      "docker run -d --name simple-cd-agent-${var.id} --restart unless-stopped --user 0:0",
      "-v /var/run/docker.sock:/var/run/docker.sock",
      "-v ${local.dir}:${local.dir}",
      "-v /etc/simple-cd-agent-${var.id}.approle:/run/approle:ro",
      "-v /root/.docker/config.json:/root/.docker/config.json:ro",
      "-e SIMPLECD_AGENT_SERVER=${var.server} -e VAULT_ADDR=${var.vault_address}",
      "-e SIMPLECD_AGENT_VAULT_AUTH=approle:${local.auth.path}:/run/approle",
      "-e SIMPLECD_AGENT_REGISTRIES=${join(",", var.registries)}",
      local.dir != local.default_dir ? "-e SIMPLECD_AGENT_DIR=${local.dir}" : "",
      "-e SIMPLECD_VAULT_KV_MOUNT=${local.kv_mount} -e SIMPLECD_VAULT_PREFIX=${local.prefix}",
      "${var.image}:${local.image_tag} agent",
    ])),
  ]) : null
}

output "approle_role_id" {
  description = "Compose: the AppRole role_id of the agent."
  value       = local.compose ? vault_approle_auth_backend_role.agent[0].role_id : null
}
