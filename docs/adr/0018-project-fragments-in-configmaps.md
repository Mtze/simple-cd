---
title: "0018 Project fragments in ConfigMaps, one Terraform configuration per project"
parent: Architecture decisions
nav_order: 18
---

# 0018 Project fragments in ConfigMaps, one Terraform configuration per project

- **Status:** Accepted
- **Date:** 2026-12-11

## Context

[ADR 0017](0017-setup-with-terraform-modules.md) sets up Vault and the target agents with Terraform modules and renders the target configuration from one Terraform configuration into the chart values.

The operations team at AET sets up every project with its own Terraform configuration and its own state, because projects need different things: a namespace, a VM, Keycloak groups.
That configuration should also declare the project and its targets in simple-cd, and the Keycloak roles and clients should come from Terraform too.
One configuration file does not fit many states: someone would have to collect the entries of every state and merge them.

Options:

- **An own Terraform provider** with resources such as `simplecd_project` and `simplecd_target`.
  It needs the configuration in Postgres and a write API, which reverses [ADR 0002](0002-target-config-in-git.md); a new token type with a role that can rewrite every target; and a separate Go module with the Terraform plugin framework, its dependencies and a signed release to the registry.
  It reports errors at `apply`, supports `import` and needs only a URL and a token.
- **A CustomResourceDefinition** `SimpleCDProject`.
  Its schema validates at `apply` and it has a status. The validation rules would exist three times (Go, CRD schema, Terraform module), Helm does not upgrade CRDs, and removing the CRD removes every project.
- **Fragments in ConfigMaps**: every project writes its part into a ConfigMap in the namespace of simple-cd; the server merges them over the file.

## Decision

- simple-cd gets **no Terraform provider and no CRD**.
- With `SIMPLECD_CONFIG_FRAGMENTS=true` (chart: `configFragments.enabled`) the server reads **project fragments**: ConfigMaps in its own namespace with the label `simple-cd/config: project` and the key `project.yaml`.
  - A fragment has its own narrow format: exactly one `project`, its `registries` and `push`, and `targets` without `project`. So a fragment cannot add a target to another project.
  - The configuration file stays, with `defaults` and, where wanted, projects and targets. The file wins over fragments; of two fragments that collide, the one that was active first stays.
  - The server checks every fragment on its own. A fragment that does not fit keeps its last accepted content in memory, and the other projects go on. There is no copy in Postgres: a fragment that is invalid when the server starts is left out until it is fixed.
  - A listing that fails changes nothing; at start it stops the server.
- The server writes a **receipt** to the ConfigMap: the annotation `simple-cd/accepted` with the SHA-256 of the active content and `simple-cd/error` with the reason for a rejection. Whoever applies a fragment waits for the hash of what they wrote.
- **Terraform** follows the same split:
  - one configuration per simple-cd instance with the modules `vault` and `keycloak` (both clients, the ID token mapper, the roles `platform-admin` and `viewer`) and the server's release;
  - one configuration per project with one module `target` per target and one module `project`, which writes the fragment, checks the receipt and creates the project's and targets' Keycloak roles with their group assignments. Groups themselves, namespaces and VMs are the project configuration's own business.
  - The module `target` gets a typed input for every target field and looks up the Vault mounts by their fixed names, so a project configuration needs no access to the state of the instance.
- The OIDC client secret reaches Vault through one documented `vault kv patch`, not through Terraform.

## Consequences

- A project is one Terraform configuration: its infrastructure, its targets in simple-cd, its roles. `terraform apply` fails when the server does not accept the fragment.
- Write access to ConfigMaps in the namespace of simple-cd is now the right to configure targets, and the server may list and patch every ConfigMap there. The operations team that applies the Terraform already holds those rights.
- ADR 0002 holds in its core: the configuration is declarative, reviewed through the repository that holds the Terraform, and not in the database. It is no longer one file.
- A rejected fragment fails `terraform apply` with the server's reason, a few seconds after the change; the reason is also in the annotation and under **Admin > Fragments**.
- Role names exist in `core` and in the Terraform modules; the end-to-end test compares them.
- The state of the instance holds the Keycloak client secret, which the Keycloak provider stores whatever we do. This is an exception to ADR 0017; project states hold no secret.
- Removing a project or a target role deletes its Keycloak role and every assignment of it.
- A provider or a CRD stays possible: the fragment format is the shape their resources would take.
