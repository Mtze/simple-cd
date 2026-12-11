output "name" {
  description = "Name of the ConfigMap that holds the fragment."
  value       = local.name
}

output "fragment" {
  description = "The project.yaml of the fragment, for simple-cd validate in CI."
  value       = local.fragment
}

output "roles" {
  description = "The Keycloak client roles of the project: name => description."
  value       = local.roles
}
