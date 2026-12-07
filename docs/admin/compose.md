---
title: Compose VMs
parent: Administrators
nav_order: 6
---

# Compose VMs

A Compose target deploys exactly one Compose file to one VM.
Projects that need more files or steps use an [Ansible target](ansible.md).

There are two ways to reach the VM:

- **With a target agent** (`agent: true`, recommended): a container on the VM holds a connection to the server and runs `docker compose` locally. The VM needs no deploy user, no SSH key and no inbound access. See [Target agents](target-agents.md#compose-target-agent) for the setup.
- **Push** (`push: true`): an executor Job next to the server connects over SSH. See [Without a target agent](#without-a-target-agent).

## What a deployment does

In the target's `dir`:

1. Write the Compose file from `.cd.yaml` as `docker-compose.yml`, through a temporary file and a rename, so a dropped connection never leaves half a file.
2. Write `.cd.env` with one line per image, for example `SERVER_IMAGE=ghcr.io/example/app-server@sha256:...`.
3. Run `docker compose pull` and `docker compose up -d --remove-orphans` with `--env-file .env` (when the VM has one) and `--env-file .cd.env`.

Because the images are pinned by digest, exactly the built variant runs.

A target agent adds a check between the files and `docker compose`:
it resolves the model with `docker compose config --format json` (remote includes off), checks it against the [Compose policy](target-agents.md#compose-policy), writes it to `.cd.resolved.json` (mode `0600`) and runs `pull` and `up` on exactly that file.
So `.env` cannot change what runs after the check.

## Prepare the directory

1. Create the directory. With a target agent the default is `/opt/simple-cd/<target id>`; the Ansible role `compose_agent` creates it.
2. Put configuration and secrets the application needs into that directory, for example `.env` and mounted config files. They stay on the VM; simple-cd never reads or overwrites them, except `docker-compose.yml`, `.cd.env` and `.cd.resolved.json`.

With a target agent, every bind mount and every `file` secret or config must stay inside this directory.

## Constraints

- `dir` must be a clean absolute path of letters, digits, `.`, `_`, `-` and `/`, and not `/`.
- Exactly one Compose file. It must use `${<NAME>_IMAGE}` for every image in `deploy.json` and must not contain `build:`.
- Variables from `.env` and `.cd.env` are available for interpolation in the Compose file. Pass them to containers explicitly, for example with `env_file: .env`.
- Changes to the Compose file need a confirmation in the deploy dialog. Changes to `.env` on the VM are invisible to simple-cd.
- With a target agent, the Compose policy refuses services with host access, such as one that mounts the Docker socket. Run such a service, for example a reverse proxy, as a separate Compose project that the VM's admin owns, joined through an external network.

## Target configuration

```yaml
targets:
  - id: app-prod
    project: example/app
    type: compose
    agent: true
    role: deploy:app-prod
    lockable: true
    jobTimeout: 10m
```

All fields are described in the [target configuration reference](configuration.md#compose-targets).

## Without a target agent

A push target needs `push: true`, `host`, `dir`, and `defaults.push` or the project's `push: true`.
The executor connects as the deploy user with the key and `known_hosts` from Vault (`StrictHostKeyChecking=yes`, batch mode) and runs the steps above on the VM.

1. Install Docker Engine with the Compose plugin (`docker compose`, not `docker-compose`).
2. Create the deploy user. The default name is `deploy`; set `ssh_user` in the Vault secret for another name.
   ```sh
   sudo useradd --create-home --shell /bin/sh deploy
   sudo usermod -aG docker deploy
   ```
   Membership in the `docker` group is equivalent to root on the VM. Use a dedicated VM per target where you can.
3. Add the public key of the simple-cd key pair to `/home/deploy/.ssh/authorized_keys`.
4. Create the deploy directory, owned by the deploy user. The executor runs `mkdir -p`, so the user needs write access to it or its parent.
5. Record the host key and store it with the private key in the target's Vault secret:
   ```sh
   ssh-keyscan -t ed25519 vm1.example.org > known_hosts
   ssh-keygen -lf known_hosts   # compare with the fingerprint on the VM
   vault kv put secret/simple-cd/targets/app-prod ssh_private_key=@id_ed25519 ssh_known_hosts=@known_hosts ssh_user=deploy
   ```

The deploy user's login shell runs the remote commands, so it must be a POSIX shell.
`host` must be a plain host name or IP address; the executor connects to port 22.
