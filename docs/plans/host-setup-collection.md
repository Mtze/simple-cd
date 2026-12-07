---
title: "Plan: Ansible collection for host setup"
nav_exclude: true
---

# Plan: Ansible collection for host setup

Status: paused (2026-12-05) in favour of [target agents](target-agent.md). Only the role `compose_agent` is built, as part of phase 4 of that plan; `deploy_user`, `compose_host` and `ansible_host` stay paused.

## Background

The discussion started with the question whether an agent on every target would make the setup easier.
Result at first: not now. Later the user decided to build target agents for Helm and Compose.
The smaller steps from that discussion were: a check run that tests a target's connection, a setup helper for hosts, `port` and `proxyJump` for Compose targets, and the registry login of the deploy user in the docs.
This plan covers the setup helper, as an Ansible collection.

## Decisions

- An Ansible collection `mtze.simple_cd` in `ansible/` of this repository, installed with `ansible-galaxy collection install` from Git. Not on Galaxy.
- Only `ansible.builtin` modules, so the collection needs no other collection (`authorized_key` lives in `ansible.posix`, so keys go in with `lineinfile`).
- Roles:
  - `deploy_user` (internal): user, POSIX login shell, authorized keys, optional groups and passwordless `sudo`, the `known_hosts` line of the host.
  - `docker`: Docker Engine and the Compose plugin from `download.docker.com`, Debian and Ubuntu only. Skipped when `docker compose version` already works, so a host with Docker from another source keeps it.
  - `compose_host`: `docker`, then `deploy_user` in the `docker` group, the deploy directories, registry logins as the deploy user.
  - `ansible_host`: `deploy_user` with `sudo`.
- The host key comes from `/etc/ssh/ssh_host_ed25519_key.pub` on the host, read over the administrator's SSH connection. It is printed and, with `simple_cd_known_hosts_file`, appended to a file on the controller, ready for `vault kv put ... known_hosts=@file`.
- No Vault access: the collection does not generate or store the key pair.
- Playbooks `mtze.simple_cd.compose_hosts` and `mtze.simple_cd.ansible_hosts` for the inventory groups `simple_cd_compose` and `simple_cd_ansible`.

## Steps

1. ADR 0015, this plan.
2. Collection: `galaxy.yml`, `meta/runtime.yml`, roles, playbooks, README.
3. Test: `ansible/tests/test.yml` runs both roles against `localhost`, checks the result and runs a second time to check that nothing changes. A CI job runs it on the GitHub runner.
4. Docs: `docs/admin/host-setup.md`, links from `compose.md` and `ansible.md`, the registry login of the deploy user in `compose.md`, `AGENTS.md`, `codebase.md`, the `verify-change` skill, `CHANGELOG.md`.

## Verified

See the bottom of this file once the test ran.
