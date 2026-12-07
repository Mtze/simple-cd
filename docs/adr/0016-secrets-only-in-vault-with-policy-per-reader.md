---
title: "0016 Secrets only in Vault, one policy per reader"
parent: Architecture decisions
nav_order: 16
---

# 0016 Secrets only in Vault, one policy per reader

- **Status:** Accepted
- **Date:** 2026-12-05

## Context

Deployment secrets already live in Vault ([ADR 0004](0004-job-per-deployment-secrets-from-vault.md)), but with two gaps:

- All executor Jobs share one Vault role, so every Job can read every secret below `secret/cd/`. With Ansible `source: repo`, everyone who gets a commit deployed can read all of them.
- The server's own secrets (database URL, OIDC client secret, GitHub App key, webhook secret, registry credentials) live in a Kubernetes Secret, and with that in etcd.

The target configuration names a Vault path for every secret, and the administrator writes the policy that makes those paths readable.
Other teams that want to run simple-cd have to design that layout and those policies themselves.
Target agents ([ADR 0015](0015-target-agents-for-helm-and-compose.md)) add a third kind of reader.

## Decision

Every secret simple-cd uses or manages lives in Vault, in one fixed layout, and each reader gets a policy that covers only its own part:

| Path (KV v2) | Content | Reader |
|---|---|---|
| `secret/simple-cd/server` | the server's own secrets | the server |
| `secret/simple-cd/targets/<target-id>` | secret Helm values and chart registry login; for push targets also the kubeconfig or the SSH key and `known_hosts` | the executor Job or the target agent of that target |
| `secret/simple-cd/_freeze`, `secret/simple-cd/targets/<target-id>/_freeze` | a switch that stops deployments of all targets or of one | every executor Job and target agent |

- The target configuration no longer names Vault paths. The path follows from the target id.
- **Server:** Kubernetes auth with its own service account and a policy that only reads `secret/simple-cd/server`. The chart no longer creates or mounts a Kubernetes Secret.
- **Executor Jobs:** each target gets its own service account, named like the target, in a namespace that only holds these service accounts. One Kubernetes auth role admits all of them; one policy template turns the service account name into the path, so a Job reads only its own target.
- **Target agents:** they log in to Vault themselves, a Helm agent with its cluster's service account token (JWT auth with the cluster's public key, so Vault needs no access to the cluster), a Compose agent with an AppRole. There is one agent per target, and one policy template turns the target id from the agent's Vault entity into the path. The agent also gets a Vault identity token and shows it to the server instead of a token from simple-cd.
- simple-cd ships the policies and Terraform modules that create everything in Vault ([ADR 0017](0017-setup-with-terraform-modules.md)). All names in Vault carry the prefix `simple-cd`, and the setup never changes Vault-wide settings such as the identity token issuer.
- The server and the executor check their own policies with `sys/capabilities-self`: the server refuses to start when it could read target secrets, and executors and agents report missing read rights before a deployment.

## Consequences

- One policy layout for everyone. A new push target needs one `vault kv put` and nothing in Vault's configuration; a new agent target is one Terraform module block.
- Every Job and every agent can only read its own target's secrets. This closes the known limit of the shared executor role and makes Ansible `source: repo` safe for other projects' secrets.
- The server still creates the Jobs and picks their service account, so a compromised server can still read push targets' secrets through Jobs. Targets with an agent keep their secrets out of the server, but the server still chooses the chart and values they are used with, so a compromised server can still get them sent out.
- Secrets shared by several targets, such as one kubeconfig for a cluster, are stored once per target.
- **Breaking:** `vault:` references in the target configuration go away, and secrets move to the new paths. No installation holds real secrets in the old layout yet, so there is no migration tool.
- Vault becomes a hard prerequisite for the server itself, not only for deployments. While Vault is down nothing deploys and a restarted server does not start; nothing is cached outside Vault to soften that. The `_FILE` settings stay for local development and tests.
- The configuration needs a target id other than `default`, because every namespace has a service account of that name.
