# Ansible collection mtze.simple_cd

Sets up simple-cd target agents on Docker hosts.
The role `compose_agent` runs one target agent container per Compose target, as described in [the target agent plan](../docs/plans/target-agent.md#compose-vm).
It uses only `ansible.builtin` modules and needs no other collection.

## Install

```sh
ansible-galaxy collection install git+https://github.com/Mtze/simple-cd.git#/ansible,main
```

## Role compose_agent

The role:

1. installs Docker Engine and the Compose plugin from `download.docker.com` when `docker compose version` fails (Debian and Ubuntu only),
2. creates the target directory with mode 0750,
3. writes `role_id` and `secret_id` to the AppRole file with mode 0600,
4. runs the container `simple-cd-agent-<target>` as root with the Docker socket, the target directory, the AppRole file and the Docker config mounted.

The container carries the label `simple-cd.config-hash`, a hash of its settings and of the AppRole file and Docker config checksums.
The role replaces the container only when it is missing, stopped or the hash differs, so a second run changes nothing.
It pulls a missing image before it removes the old container, so a failed pull leaves the running agent alone.

| Variable | Default | Meaning |
|---|---|---|
| `simple_cd_target` | required | target id |
| `simple_cd_server` | required | URL of the simple-cd server |
| `simple_cd_vault_address` | required | URL of Vault |
| `simple_cd_registries` | required | list of allowed image prefixes |
| `simple_cd_role_id`, `simple_cd_secret_id` | required | AppRole credentials of the target; keep the secret-id in Ansible Vault |
| `simple_cd_agent_version` | required | tag of the agent image |
| `simple_cd_agent_image` | `ghcr.io/mtze/simple-cd-executor` | agent image |
| `simple_cd_dir` | `/opt/simple-cd/<target>` | target directory, mounted at the same path |
| `simple_cd_approle_file` | `/etc/simple-cd-agent-<target>.approle` | AppRole file, mounted at `/run/approle` |
| `simple_cd_approle_owner` | `root` | owner of the AppRole file |
| `simple_cd_vault_kv_mount` | `secret` | KV v2 mount |
| `simple_cd_vault_prefix` | `simple-cd` | path prefix in the KV mount |
| `simple_cd_docker_config` | `/root/.docker/config.json` | registry logins, mounted read-only when the file exists |
| `simple_cd_install_docker` | `true` | install Docker when it is missing |
| `simple_cd_ca_file` | empty | private CA bundle on the host, mounted at `/run/ca.pem` |
| `simple_cd_compose_allow` | `[]` | Compose services that skip the policy check, as `service=hash` |

Several agents on one host do not protect each other: every container with the Docker socket is root on the host.
Put targets that need isolation on separate hosts.

## Example

`playbooks/compose_agents.yml` runs the role for the inventory group `simple_cd_compose_agents`:

```yaml
# inventory.yml
simple_cd_compose_agents:
  hosts:
    prompt-dev.example.org:
      simple_cd_target: prompt-dev
      simple_cd_role_id: 8f2c...
      simple_cd_secret_id: "{{ vault_prompt_dev_secret_id }}"
  vars:
    simple_cd_server: https://cd.example.org
    simple_cd_vault_address: https://vault.example.org
    simple_cd_agent_version: 0.2.0
    simple_cd_registries: [ghcr.io/prompt-edu/prompt, docker.io/library/postgres, docker.io/library/nginx]
```

```sh
ansible-playbook -i inventory.yml mtze.simple_cd.compose_agents
```

One run updates the agents of all hosts; raise `simple_cd_agent_version` to update them.

## Test

`tests/run.sh` runs the role twice against the local Docker daemon with a stand-in image and checks that the second run changes nothing and that a new secret-id replaces the container.
