---
title: "0017 Setup with Terraform modules"
parent: Architecture decisions
nav_order: 17
---

# 0017 Setup with Terraform modules

- **Status:** Accepted
- **Date:** 2026-12-05

## Context

A target with an agent ([ADR 0015](0015-target-agents-for-helm-and-compose.md)) needs objects in three places: an identity and a role in Vault ([ADR 0016](0016-secrets-only-in-vault-with-policy-per-reader.md)), the agent in the cluster or on the VM, and an entry in the target configuration.
The first plan was a shell script for Vault and a setup assistant that prints about ten `vault`, `kubectl` and `helm` commands per target.
Commands that someone copies leave nothing behind that says what exists: a removed target keeps its identity in Vault, and nobody notices a policy changed by hand.

AET manages Vault and its Rancher projects with Terraform and wants to manage simple-cd the same way.

## Decision

Setup runs through two Terraform modules in `deploy/terraform/`, built on the `hashicorp/vault`, `hashicorp/kubernetes` and `hashicorp/helm` providers:

- **`vault`**, once per Vault: policies, auth mounts and roles, and the key for agent identity tokens.
- **`target`**, once per target: the agent's identity in Vault, the agent in a Helm cluster, and the target's configuration entry as an output.

- simple-cd gets **no Terraform provider of its own**. The target configuration stays a file in Git ([ADR 0002](0002-target-config-in-git.md)); Terraform renders it from the modules' outputs into the chart values.
- There is no second setup path through shell scripts. Teams without a Terraform setup apply the modules from a laptop with local state.
- Secret values, the AppRole secret-id of a Compose agent and the conversion of a cluster's signing keys stay outside Terraform, each as one documented command.
- The UI gets no setup assistant for now. It shows the live status of every agent; a form that writes the module block can follow.

## Consequences

- One module block and one `terraform apply` add a target. Removing the block removes its identity in Vault and the agent, and `terraform plan` shows changes made by hand.
- simple-cd fits into a Terraform configuration next to Rancher projects, without an API for writing configuration.
- Terraform, or OpenTofu, becomes a prerequisite for the setup. The end-to-end test and the local stack run it from a container image.
- Whoever applies the Terraform holds admin rights on simple-cd's objects in Vault, on the target clusters and on the configuration at once. The state holds no secret values and no secret-ids.
- A Compose VM still needs commands on the VM; Terraform does not reach it.
- A provider with resources such as `simplecd_target` would need a write API and the configuration in the database. That stays possible later and is not built now.
