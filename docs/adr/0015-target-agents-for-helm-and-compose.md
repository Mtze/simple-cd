---
title: "0015 Target agents for Helm and Compose targets"
parent: Architecture decisions
nav_order: 15
---

# 0015 Target agents for Helm and Compose targets

- **Status:** Accepted
- **Date:** 2026-12-05

## Context

Today every deployment runs as an executor Job next to the server ([ADR 0004](0004-job-per-deployment-secrets-from-vault.md)).
The Job reads a kubeconfig or an SSH key from Vault and reaches out to the target.
Before the first deploy, an administrator therefore sets up Vault with Kubernetes auth, builds a kubeconfig from a service account token, or creates a deploy user with a key pair and copies the host key into `known_hosts`, and opens the network from the executor pods to the cluster API or to port 22 of the VM.
Each step can go wrong silently, and the error only shows up in the first real deployment.
On the AET dev deployment, Vault exists but is not connected to simple-cd yet, and the VM is only reachable through a gateway host.

Argo CD, the GitLab agent for Kubernetes and self-hosted GitHub runners solve the same problem with a program at the target that connects out to the server.

## Decision

simple-cd gets a **target agent**: a small program that runs at a Helm cluster or on a Compose VM, holds a connection to the server, takes the deployments of its target, runs them locally with the existing executor code and reports the state of the install.

- The target agent is the recommended way for Helm and Compose targets: a target sets `agent: true`, and the documentation and examples lead with it.
- **One agent per target.** The agent is named like the target, has rights only in the target's namespace or directory, and reads only its target's secrets. A Helm agent runs in a namespace of its own, so nothing the target deploys can take its identity. The agent checks every job against its own installation instead of trusting the spec. Shared agents for several targets can follow later without breaking anything.
- Setup runs through Terraform modules ([ADR 0017](0017-setup-with-terraform-modules.md)), and the UI shows live whether a target's agent is connected and its checks pass. The configuration stays in Git ([ADR 0002](0002-target-config-in-git.md)).
- The push model stays for targets that set `push: true` and for all Ansible targets: an executor Job next to the server with secrets from Vault.
- The connection is outbound from the agent: Server-Sent Events from the server to the agent, plain HTTP `POST` from the agent to the server, under `/agent/v1/`. No gRPC, so no new dependencies, and the stream goes through the same Gateway as the UI's streams.
- Identity and secrets come from Vault ([ADR 0016](0016-secrets-only-in-vault-with-policy-per-reader.md)): the agent logs in to Vault at the target, reads only its target's secret and shows the server a Vault identity token. simple-cd issues no agent tokens and accepts no cookies on `/agent/v1/`.
- The agent uses the cluster rights of its service account or the local Docker daemon; there are no kubeconfigs or SSH keys for it.
- The agent reports the install state of its target (release status, ready workloads, running image digests, container health) from an allowlist of fields, so the UI shows health and drift.

## Consequences

- Targets with an agent need no kubeconfig, no SSH key, no `known_hosts` and no inbound network access. They need outbound HTTPS to the server, to Vault and to the registries.
- Administrators install and update one more program per target: a Helm release in a namespace next to the target's, or a container on the VM. Each Compose target holds one Vault AppRole credential; a cluster holds none.
- A preview agent creates namespaces, so it cannot be held to one namespace by RBAC alone. An admission policy holds it to its own preview namespaces; that needs Kubernetes 1.30.
- Many targets in one cluster mean many small agent pods. Several targets on one VM mean several agent containers with the Docker socket, which do not protect each other.
- A deploy to a target whose agent is offline is refused; auto-deploys and preview teardowns wait.
- The server gets a second public interface besides the UI, the API, `/mcp` and the webhooks. A stolen agent credential reveals that target's specs and secret and can report false results or state, but cannot start deployments or reach other targets.
- A compromised server never receives the secrets of targets with an agent, but it still chooses the chart and values they are used with, so it can still get them sent out. The agent's own checks (target, namespace or directory, registries, Compose policy) narrow this; they do not close it.
- Logs and state of agent targets travel through Postgres instead of the Kubernetes log API.
- Deployments of one target (several previews at once) run in the agent's pod, not each in its own hardened pod.
