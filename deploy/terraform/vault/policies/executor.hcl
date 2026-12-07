# simple-cd-executor: an executor Job runs as the service account named like its target,
# so it reads that target's secret and the freeze switches, nothing else.
# ${k8s} is the accessor of the Kubernetes auth mount simple-cd-kubernetes.
path "${mount}/data/${prefix}/targets/{{identity.entity.aliases.${k8s}.metadata.service_account_name}}" {
  capabilities = ["read"]
}

path "${mount}/data/${prefix}/targets/{{identity.entity.aliases.${k8s}.metadata.service_account_name}}/_freeze" {
  capabilities = ["read"]
}

path "${mount}/data/${prefix}/_freeze" {
  capabilities = ["read"]
}
