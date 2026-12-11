---
title: Target configuration
parent: Administrators
nav_order: 8
---

# Target configuration reference
{: .no_toc }

The target configuration is one YAML file that lists projects and targets.
It describes what a target is, never what state it is in: locks, maintenance and deployments live in Postgres.
Keep it in Git, roll it out with the Helm chart (`values.config`, rendered into a ConfigMap) and check it with `simple-cd validate` in CI.
The [Terraform module `target`](terraform.md) returns the entry of each target as its output `config`.
The configuration names no secrets: every target's secrets live in Vault at `secret/simple-cd/targets/<id>`, see [Vault](vault.md#layout).

1. TOC
{:toc}

## Rules for the whole file

- Unknown keys are errors, so a typo never changes behaviour silently.
- Validation reports every problem at once.
- Durations are Go durations (`90s`, `30m`, `1h30m`) or whole days with a `d` suffix (`90d`).

## Example

```yaml
defaults:
  lockDuration: 1h
  jobTimeout: 30m
  previewTTL: 72h
  logRetention: 90d
  auditRetention: 365d
  artifactRetention: 30d
  keepBranchArtifacts: 50
  registries: [ghcr.io/example/]

projects:
  example/app:
    registries: [ghcr.io/example/, registry.example.org/app/]
  example/tools:
    push: true            # allows targets without a target agent

targets:
  - id: app-test
    project: example/app
    type: helm
    agent: true
    lockable: true
    namespace: app
    release: app

  - id: app-previews
    project: example/app
    type: helm
    agent: true
    preview: true
    previewTTL: 48h
    autoDeploy:
      from: [pr]
    values:
      ingress:
        className: nginx

  - id: app-prod
    project: example/app
    type: compose
    agent: true
    role: deploy:app-prod
    dir: /opt/app
    jobTimeout: 10m

  - id: tools-vm
    project: example/tools
    type: ansible
    ansible:
      source: git@github.com:example/infra.git
      ref: main
      playbook: playbooks/tools.yml
      inventory: inventories/prod
```

## `defaults`

| Field | Default | Meaning |
|---|---|---|
| `lockDuration` | `1h` | how long a deploy locks a lockable target |
| `jobTimeout` | `30m` | maximum run time of a deployment; the executor Job is killed after it |
| `previewTTL` | `72h` | how long a preview lives after its last deploy |
| `logRetention` | `90d` | stored deployment logs are deleted after this time |
| `auditRetention` | `365d` | audit events are deleted after this time |
| `artifactRetention` | `30d` | artifacts of closed pull requests are deleted this long after their last update |
| `keepBranchArtifacts` | `50` | branch artifacts kept per branch, and release artifacts kept per project |
| `registries` | none | allowed registry prefixes for images and charts, used when a project sets none |
| `push` | `false` | allows push targets (`push: true` and every Ansible target) in every project |

A missing or zero value takes the default.
Retention is explained in [Operations](operations.md#retention).

## `projects`

A map from `owner/repo` to project settings.
Listing a project is optional: every project named by a target exists too.
List a project when it needs its own registries, or to show it in the UI before it has targets.

| Field | Default | Meaning |
|---|---|---|
| `registries` | `defaults.registries` | allowed registry prefixes for this project's images and charts |
| `push` | `defaults.push` | `true` allows push targets in this project, `false` forbids them |

Registry prefixes are plain string prefixes of `host/path`.
Prefixes match whole path components: `ghcr.io/example` and `ghcr.io/example/` both allow `ghcr.io/example/app`, but not `ghcr.io/example-evil/app`.

Validation: the key must match `owner/repo` (letters, digits, `_`, `.`, `-`).
GitHub names are case-insensitive; simple-cd matches repositories case-insensitively and uses the spelling from this file.

## `targets`

A list of targets.
Fields that apply to every type:

| Field | Required | Default | Meaning |
|---|---|---|---|
| `id` | yes | | stable key of the target. Lowercase letters, digits and `-`, starting and ending with a letter or digit, at most 63 characters, unique. |
| `project` | yes | | `owner/repo` of the project the target belongs to |
| `type` | yes | | `helm`, `compose` or `ansible`. The id `default` is reserved, because executor Jobs run as the service account named like their target |
| `agent` | Helm and Compose: one of the two | `false` | `true`: a [target agent](target-agents.md) at the target runs the deployments. Recommended. Not for Ansible targets |
| `push` | Helm and Compose: one of the two | `false` | `true`: an executor Job next to the server runs the deployments, with credentials from Vault. Ansible targets are always push. Needs `defaults.push` or `projects.<owner/repo>.push` |
| `role` | no | none | an extra Keycloak client role needed to deploy, for example `deploy:app-prod` |
| `url` | no | none | `http` or `https` URL of the running environment; the UI shows an **Open** button. Preview targets may use `{pr}` for the pull request number, for example `https://pr-{pr}.app.example.org` |
| `lockable` | no | `false` | a deploy locks the target for `lockDuration` |
| `lockDuration` | no | `defaults.lockDuration` | lock duration for this target, positive |
| `jobTimeout` | no | `defaults.jobTimeout` | maximum deployment run time for this target, positive |
| `autoDeploy.from` | with `autoDeploy` | | sources allowed to auto-deploy: any of `pr`, `branch`, `release`, not empty |
| `autoDeploy.branches` | no | all branches | only for `from: [branch]`: branch names that may auto-deploy |
| `mcp` | no | `true` | `false` refuses deploys, lock releases and maintenance changes through the [MCP endpoint](../reference/mcp.md) on this target; agents can still read it |

Every target needs at least one allowed registry, from its project or from `defaults.registries`.

A push target's executor Job starts in the server's cluster, so a compromised server could reach its secrets.
That is why push needs an explicit `push: true` in `defaults` or the project; prefer `agent: true`.

An auto-deploy needs both the target's rule and a request in `deploy.json`.
`branches` only filters branch artifacts; pull request and release artifacts are not filtered by branch.

### Helm targets

| Field | Required | Default | Meaning |
|---|---|---|---|
| `namespace` | yes, except previews | | namespace of the release, a valid Kubernetes name. It must exist. Not allowed on preview targets. With an agent, it must equal the target agent's namespace |
| `release` | no | repository name in lower case | Helm release name, a valid Kubernetes name. Set it when the repository name contains characters such as `_` or `.`. |
| `values` | no | none | inline YAML values. Secret values go into the key `values` of the target's Vault secret |
| `preview` | no | `false` | one namespace per pull request, see below |
| `previewTTL` | no | `defaults.previewTTL` | only with `preview: true`, positive |

Values are merged in this order, later wins (maps merge, everything else replaces):

1. the chart's defaults,
2. the values file from the repository (`.cd.yaml`: `helm.targets.<id>.values`),
3. `values` from the target configuration, then the key `values` of the target's Vault secret,
4. the rendered `helm.set` entries from `.cd.yaml`, with `helm.targets.<id>.set` added.

The executor or the target agent writes the result to one file and runs `helm upgrade --install <release> <chart> --version <version> --namespace <namespace> --values <file> --wait --timeout <t>`.
The Helm timeout `t` is `jobTimeout` minus 2 minutes, or three quarters of `jobTimeout` when it is 4 minutes or less, so Helm reports its own timeout before the Job is killed.

#### Preview targets

`preview: true` turns a Helm target into a preview target:

- it accepts only pull request artifacts,
- the namespace is `pr-<repo>-<pr>`, derived per pull request (so `namespace` must not be set),
- it cannot be `lockable`,
- each pull request is its own slot,
- previews are removed after `previewTTL` without a deploy, and when the pull request closes.

### Compose targets

| Field | Required | Meaning |
|---|---|---|
| `host` | with `push` | host name or IP address of the VM, SSH on port 22. Not with `agent` |
| `dir` | with `push` | absolute directory on the VM for `docker-compose.yml`, `.cd.env` and your `.env`. With `agent` the default is `/opt/simple-cd/<id>`, and it must equal the target agent's directory |

A push target reads `ssh_private_key`, `ssh_known_hosts` and `ssh_user` from its Vault secret.
See [Compose VMs](compose.md).

### Ansible targets

| Field | Required | Meaning |
|---|---|---|
| `ansible.source` | yes | `repo` (the app repository at the artifact's commit) or a Git URL |
| `ansible.ref` | for Git URLs | branch, tag or commit to check out |
| `ansible.playbook` | for Git URLs | playbook path in the repository. With `source: repo` the playbook comes from `.cd.yaml`. |
| `ansible.inventory` | yes | inventory path in the repository |

Ansible targets are push targets: they need `defaults.push` or `projects.<owner/repo>.push`.
The executor reads `ssh_private_key`, optionally `ssh_known_hosts` and `ssh_user`, from the target's Vault secret.

See [Ansible targets](ansible.md).

## Project fragments

A project can bring its own part of the configuration, so that projects with separate Terraform configurations do not share one file ([ADR 0018](../adr/0018-project-fragments-in-configmaps.md)).
A fragment is a ConfigMap in the namespace of simple-cd with the label `simple-cd/config: project` and the key `project.yaml`:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: simple-cd-project-app
  namespace: simple-cd
  labels:
    simple-cd/config: project
data:
  project.yaml: |
    project: example/app
    registries: [ghcr.io/example/app]
    targets:
      - id: app-test
        type: helm
        agent: true
        namespace: app
        lockable: true
```

Turn fragments on with the chart value `configFragments.enabled` (`SIMPLECD_CONFIG_FRAGMENTS=true`).
The name of the ConfigMap is free; the field `project` decides.

| Field | Default | Meaning |
|---|---|---|
| `project` | required | `owner/repo`; a fragment holds exactly one project |
| `registries` | `defaults.registries` | like [`projects.<name>.registries`](#projects) |
| `push` | `defaults.push` | like `projects.<name>.push` |
| `targets` | none | [targets](#targets) of this project, without `project` |

Rules:

- `defaults` come only from the configuration file. The file can still list projects and targets, and it wins: a fragment cannot name a project or a target id that the file already has.
- A project lives in one fragment, and target ids are unique across the file and all fragments. Of two fragments that collide, the one that was active first stays.
- The server checks every fragment on its own, every 10 seconds. A fragment that does not fit keeps its last accepted content, and no other project is affected.
- Deleting the ConfigMap removes the project like removing it from the file: the history stays.
- When the server cannot list the ConfigMaps, it keeps the accepted fragments. It refuses to start while the listing fails.
- A fragment that is invalid when the server starts is left out until it is fixed: the server has no accepted content of it yet.
- A push target in a fragment needs its service account in the executor namespace, like every push target outside `values.config`.

The server writes a receipt to the ConfigMap as annotations:

| Annotation | Content |
|---|---|
| `simple-cd/accepted` | the SHA-256 (hex) of the `project.yaml` that is active; missing when none is |
| `simple-cd/error` | why the current content is not active; missing when it is |

Whoever writes a fragment waits until `simple-cd/accepted` is the hash of what they wrote; the Terraform module `project` does that.
**Admin > Fragments** lists every fragment with its status, and the banner of a platform admin names rejected ones.

Whoever may write ConfigMaps in the namespace of simple-cd can configure targets, see [Security](security.md#trust-boundaries).

## Removed fields

Secrets no longer appear in the configuration.
`simple-cd validate` names each removed field and where its secret lives now:

| Removed | Now |
|---|---|
| `cluster: vault:...` | `push: true` (or `agent: true`); the kubeconfig is the key `kubeconfig` of `secret/simple-cd/targets/<id>` |
| `values: vault:...` | the key `values`; inline `values` stay |
| `registryCredentials: vault:...` | the keys `registry_username` and `registry_password` |
| `ssh: vault:...` (Compose) | `push: true` with `host`; the keys `ssh_private_key`, `ssh_known_hosts`, `ssh_user` |
| `ansible.credentials: vault:...` | the keys `ssh_private_key`, `ssh_known_hosts`, `ssh_user` |

The key names inside the secrets changed too: `private_key` is now `ssh_private_key`, `known_hosts` is `ssh_known_hosts`, `user` is `ssh_user`, and the registry `username` and `password` are `registry_username` and `registry_password`.

## Changing the configuration

- The server checks the mounted file every 10 seconds and reloads it when the content changed. No restart is needed.
- An invalid file never becomes active: the server keeps the previous configuration, logs the error and shows platform admins a banner with the message.
- A removed target is not cleaned up. Running push deployments finish, the history stays, pending ones fail, and its previews show up as orphaned. A job of its target agent fails with "target removed from the configuration".
- A new push target needs its service account in the executor namespace. The chart creates one per push target in `values.config`; for a configuration managed elsewhere, create it yourself.
- A renamed target counts as removed and newly created.
- [Project fragments](#project-fragments) follow the same rules, each on its own.

More in [Operations](operations.md#configuration-reload).

## Validate

```sh
simple-cd validate config.yaml
# ok: 2 projects, 5 targets
simple-cd validate config.yaml project-app.yaml project-tools.yaml   # with project fragments
```

More files are the `project.yaml` of [project fragments](#project-fragments); `validate` checks them together with the configuration.

The container image works too: `docker run --rm -v "$PWD":/work ghcr.io/mtze/simple-cd:<version> validate /work/config.yaml`.
