---
title: "Plan: project fragments and Terraform per project"
nav_exclude: true
---

# Plan: project fragments and Terraform per project

Status: in progress (2026-12-11). Decision in [ADR 0018](../adr/0018-project-fragments-in-configmaps.md); builds on the Terraform modules of [ADR 0017](../adr/0017-setup-with-terraform-modules.md).

## Background

The discussion started with the question whether simple-cd needs its own Terraform provider.
First result: no, the modules of ADR 0017 render the configuration file.
Then the user described how AET works: the operations team (ITG) applies one Terraform configuration per project, each with its own state, which creates the namespace, the VM and the Keycloak groups of the project and should also declare the project and its targets in simple-cd.
One file cannot come from many states, so the question was open again: a provider with a write API, a CRD, or fragments in ConfigMaps.
The user chose fragments in ConfigMaps.

## Decisions

1. **Who applies:** the operations team, for every project, in separate Terraform configurations. simple-cd needs no permission check per project.
2. **No provider, no CRD:** project fragments in ConfigMaps.
3. **Format:** one fragment per project with `project`, `registries`, `push` and `targets` without `project`. The file wins over fragments; the name of the ConfigMap is free.
4. **Failures:** a fragment that does not fit keeps its last accepted content in memory; an invalid fragment at server start is left out (shortcut, no copy in Postgres); a failed listing changes nothing and stops the server at start.
5. **Keycloak:** the instance configuration creates the clients, the mapper, `platform-admin` and `viewer`. The project configuration creates the project and target roles and assigns them to groups (`exhaustive = false`); it creates the groups itself, outside the modules.
6. **Modules:** one `target` call per target (it needs the providers of its own cluster) and one `project` call per configuration.
7. **Vault across states:** `target` looks up the auth mounts by their fixed names with data sources; no remote state.
8. **Receipt:** the server writes `simple-cd/accepted` and `simple-cd/error`; the module `project` waits and checks the hash. The first plan was `kubernetes_manifest` with its `wait` block. Against a real cluster that fails every update with "Provider produced inconsistent result after apply", because the server changes an annotation of the object during the apply, and `computed_fields` does not prevent it (provider 3.6.0). So the module writes a plain ConfigMap that ignores annotation changes, waits 15 seconds and reads the receipt; a rejection fails the apply with the server's reason.
9. **Switch:** `SIMPLECD_CONFIG_FRAGMENTS=true`, chart `configFragments.enabled`, only the server's own namespace. The file keeps `projects` and `targets` for good.
10. **Delivery:** two pull requests on top of the target agents: the server first, then the modules.

## Steps

### 1. Server and chart

- `internal/config`: `Fragment`, `FragmentSource`, the merge with one last good version per fragment, `Holder.UseFragments`, `Holder.Fragments`; `LastError` names rejected fragments.
- `internal/runner`: `ConfigFragments` lists the ConfigMaps and writes the receipt with a merge patch.
- `cmd/simple-cd`: `SIMPLECD_CONFIG_FRAGMENTS`, `simple-cd validate config.yaml project.yaml ...`.
- API and UI: `GET /api/admin/fragments`, **Admin > Fragments**.
- Chart: `configFragments.enabled`, a Role for ConfigMaps in the release namespace.
- Docs: configuration, installation, operations, security, environment, API, codebase, changelog.

### 2. Terraform modules

- `target`: typed inputs with validation for every target field, Ansible targets, Vault mounts through data sources, the entry without `project`.
- `project` (new): the fragment as a ConfigMap with the check of the receipt, service accounts of push targets, project and target roles, group assignments.
- `keycloak` (new): both clients, the ID token mapper, `platform-admin` and `viewer`.
- `examples/`: an instance configuration and a project configuration.
- End-to-end test: fragments on, one project through the module `project`, a comparison of `GET /api/admin/roles` with the modules' roles.
- Docs: `terraform.md`, `keycloak.md`, `installation.md`, changelog.

## Open points

- Rotating the OIDC client secret through Terraform.
- A copy of accepted fragments in Postgres, if an invalid fragment across a restart turns out to hurt in practice.

## Verified

See the pull requests: the server in Mtze/simple-cd#8, the modules in the one that follows it.
