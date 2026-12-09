---
title: Administrators
nav_order: 5
has_children: true
---

# Administrators

This section is for the platform team that installs and runs simple-cd.

## What you need

| Dependency | Used for | Page |
|---|---|---|
| Kubernetes cluster | runs the server, and one executor Job per deployment of a push target | [Installation](installation.md) |
| PostgreSQL | all runtime state (CI tests against Postgres 18) | [Installation](installation.md) |
| Keycloak | login (OIDC) and roles | [Keycloak](keycloak.md) |
| GitHub App | webhooks, reading artifacts and files, reporting deployments | [GitHub App](github-app.md) |
| HashiCorp Vault | every deployment secret (KV v2), the identities of executor Jobs and target agents | [Vault](vault.md) |
| Terraform or OpenTofu | sets up Vault and every target | [Terraform](terraform.md) |
| Target clusters, VMs, hosts | where deployments go, best with a target agent | [Target agents](target-agents.md), [Target clusters](target-clusters.md), [Compose VMs](compose.md), [Ansible targets](ansible.md) |

## Setup order

1. Create the GitHub App and the Keycloak client, and apply the Terraform module [`vault`](terraform.md#module-vault).
2. Create the Kubernetes Secret and install the Helm chart.
3. Add each target with the Terraform module [`target`](terraform.md#module-target): it installs the [target agent](target-agents.md) in a Helm cluster and prints the setup of a Compose VM.
4. Write each target's secrets to Vault and add the module outputs to the [target configuration](configuration.md).
5. Optional: turn on the MCP endpoint for [coding agents](agents.md).

## Onboarding a project

1. Install the GitHub App on the repository.
2. Add its targets with the `target` module, put the outputs into the target configuration and roll it out. The server reloads it without a restart. **Admin > Agents** shows when the target agents are connected.
3. Create the Keycloak roles for the project with the [script](keycloak.md#create-project-roles) and assign them.
4. For Compose targets: create `.env` and config files on the VM.
5. The developers add `.cd.yaml` and the `cd-publish` action, see [Getting started](../users/getting-started.md).

## Running it

- [Operations](operations.md): backups, retention, config reload, upgrades, scaling, health checks, logs.
- [Security model](security.md): trust boundaries and hardening.
- [Target agents](target-agents.md): install, checks, drift, troubleshooting.
- [Coding agents (MCP)](agents.md): turn on the endpoint, keep agents off production, follow what they did.
- [Environment variables](../reference/environment.md): every setting of the server and the executor.
