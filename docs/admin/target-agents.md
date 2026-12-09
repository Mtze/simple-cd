---
title: Target agents
parent: Administrators
nav_order: 4.5
---

# Target agents
{: .no_toc }

A target agent is a small program at a Helm cluster or on a Compose VM.
It holds a connection to the server, takes the deployments of its target, runs them locally and reports what is installed.
It is the recommended way for Helm and Compose targets (`agent: true`); Ansible targets stay push.

1. TOC
{:toc}

## How it works

- **One target, one target agent.** It serves exactly the target in its Vault identity and has rights only in that target's namespace or directory.
- It connects out to the server under `/agent/v1/` and shows a [Vault identity token](vault.md#identity-tokens). simple-cd issues no tokens of its own. The [protocol](../reference/agent-protocol.md) describes the details.
- It reads only its own target's secret from Vault. The secrets never pass through the server.
- It uses the cluster rights of its service account or the local Docker daemon: no kubeconfig, no SSH key, no `known_hosts`, no inbound access.
- It checks every job against its own installation before it runs it, see [Security](security.md#target-agents).
- It is the executor image with the argument `agent`: `ghcr.io/mtze/simple-cd-executor:<version> agent`. Its settings are in the [environment reference](../reference/environment.md#target-agent-simple-cd-executor-agent).

The target needs outbound HTTPS to the server, to Vault and to the registries, and the Gateway in front of the server must keep streams open for 15 minutes (see [Installation](installation.md#gateway)).

## Helm target agent

### With Terraform

The [`target` module](terraform.md#module-target) creates everything for one target: the Vault entity and JWT role, the target agent's namespace `simple-cd-agent-<id>` with Pod Security `restricted`, the target namespace with Pod Security `baseline` (warn and audit `restricted`), and the `simple-cd-agent` release.
Its output `config` is the target's configuration entry.

```hcl
module "app_test" {
  source        = "github.com/Mtze/simple-cd//deploy/terraform/target?ref=v0.2.0"
  providers     = { kubernetes = kubernetes.aet_dev, helm = helm.aet_dev }
  vault         = module.simple_cd_vault
  server        = "https://cd.example.org"
  vault_address = "https://vault.example.org"
  id            = "app-test"
  project       = "example/app"
  type          = "helm"
  cluster       = "aet-dev"
  namespace     = "app"
  registries    = ["ghcr.io/example"]
  config        = { lockable = true }
}
```

`create_namespace = false` leaves the target namespace to someone else, for example a Rancher project.
`install = false` creates nothing in the cluster and returns the commands in the output `helm_command`.

### With the chart

The chart `deploy/helm/simple-cd-agent` installs one target agent.
Install it into the namespace `simple-cd-agent-<target id>`: the chart takes the target id from that name, and the Vault JWT role binds exactly that namespace.

```sh
kubectl create namespace simple-cd-agent-app-test
kubectl label namespace simple-cd-agent-app-test pod-security.kubernetes.io/enforce=restricted
helm upgrade --install simple-cd-agent deploy/helm/simple-cd-agent --namespace simple-cd-agent-app-test \
  --set targetNamespace=app --set server=https://cd.example.org \
  --set vault.address=https://vault.example.org --set vault.auth=jwt:simple-cd-jwt-aet-dev/app-test \
  --set 'registries={ghcr.io/example}'
```

| Value | Default | Meaning |
|---|---|---|
| `targetNamespace` | | the namespace the target agent deploys into; required unless `previews` |
| `previews` | `false` | a preview target, see [Previews](#previews) |
| `previewPodSecurity` | `baseline` | Pod Security level of new preview namespaces |
| `server` | | URL of the simple-cd server, required |
| `vault.address`, `vault.auth` | | Vault URL and `jwt:<mount>/<role>`, required |
| `vault.kvMount`, `vault.prefix` | `secret`, `simple-cd` | the [Vault layout](vault.md#layout) |
| `registries` | | allowed chart registry prefixes, required |
| `slots` | `2` | jobs at once |
| `terminationGracePeriodSeconds` | `1800` | equals the job timeout, so a rollout lets running jobs finish |
| `ca.configMap`, `ca.key` | `""`, `ca.crt` | a ConfigMap with a private CA |
| `image.*`, `imagePullSecrets`, `replicaCount`, `resources`, `extraEnv` | | as usual |

The chart creates the service account `simple-cd-agent`, binds it to `admin` in the target namespace only, and lets it read that namespace's Pod Security labels.
The target agent runs outside the target namespace, so nothing deployed there can start a pod with its service account and take its Vault identity.
Its pod runs non-root with a read-only root filesystem, keeps job secrets in a memory volume and logs in to Vault with a projected token of audience `vault` that lives 10 minutes.

`admin` covers namespaced objects only; charts with CRDs or cluster-scoped objects need more.
Image pull secrets in the target namespace stay your part.

### Previews

A preview target agent (`previews: true`, module `previews = true`) creates one `pr-*` namespace per pull request.
It gets no cluster-wide `admin`:

- A ClusterRole lets it get, list, create and delete namespaces, create role bindings and bind `admin`, and on Rancher `updatepsa` on projects. It creates the preview namespace with its labels `cd/managed`, `cd/target` and `cd/pr` in one request and binds itself to `admin` there.
- A `ValidatingAdmissionPolicy` per target agent holds it to its own preview namespaces: it creates only `pr-*` namespaces with its labels and Pod Security level, deletes only its own and writes nowhere else.
- The target agent proves the policy with a dry-run RoleBinding in its own namespace and takes no preview job until that is refused.

This needs Kubernetes 1.30.
On Rancher, the admission webhook `rancher.cattle.io.namespaces.create-non-kubesystem` refuses a namespace with Pod Security labels unless its creator may `updatepsa` on `projects.management.cattle.io`; the chart grants that. Without Rancher the rule does nothing.
A preview chart is code from a pull request; add a NetworkPolicy for preview namespaces yourself.

## Compose target agent

The target agent runs as a root container with the Docker socket, the target directory mounted at the same path, and an AppRole file with `role_id` and `secret_id`.
Docker socket access is root on the VM anyway.

1. Apply the [`target` module](terraform.md#module-target) with `type = "compose"`. It creates the Vault entity and AppRole, and its output `vm_setup` prints the commands for the VM with the `role_id` filled in.
2. Issue a secret-id as a Vault admin. Terraform never does, so the secret-id stays out of its state:

   ```sh
   vault write -f -field=secret_id auth/simple-cd-approle/role/prompt-dev/secret-id
   ```

3. Set up the VM with the Ansible role or by hand.

### With the Ansible role

The collection `mtze.simple_cd` in `ansible/` has the role `compose_agent`.
It installs Docker when `docker compose version` fails (Debian and Ubuntu), creates the directory and the AppRole file, and keeps the target agent's container at the wanted version.
A second run changes nothing; one playbook run updates the target agents of all VMs.
`ansible/README.md` lists its variables.

```sh
ansible-galaxy collection install git+https://github.com/Mtze/simple-cd.git#/ansible,main
ansible-playbook -i inventory.yml mtze.simple_cd.compose_agents
```

### With docker run

```sh
install -d -m 0750 /opt/simple-cd/prompt-dev
install -m 0600 /dev/null /etc/simple-cd-agent-prompt-dev.approle
# write two lines into it: role_id=<from the module output> and secret_id=<from step 2>
docker run -d --name simple-cd-agent-prompt-dev --restart unless-stopped --user 0:0 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /opt/simple-cd/prompt-dev:/opt/simple-cd/prompt-dev \
  -v /etc/simple-cd-agent-prompt-dev.approle:/run/approle:ro \
  -v /root/.docker/config.json:/root/.docker/config.json:ro \
  -e SIMPLECD_AGENT_SERVER=https://cd.example.org -e VAULT_ADDR=https://vault.example.org \
  -e SIMPLECD_AGENT_VAULT_AUTH=approle:simple-cd-approle:/run/approle \
  -e SIMPLECD_AGENT_REGISTRIES=ghcr.io/prompt-edu/prompt,docker.io/library/postgres \
  ghcr.io/mtze/simple-cd-executor:0.2.0 agent
```

- The Docker config mount carries registry logins for private images. Leave it out when all images are public.
- The secret-id does not expire. To rotate it, issue a new one, write it into the file, restart the target agent and destroy the old one.
- Several targets on one VM run one target agent container each. They do not protect each other; put targets that need isolation on separate VMs.

### Compose policy

The target agent checks the resolved Compose model before it runs it.
The check is an allowlist, so a new Compose feature needs a release of the target agent.

| Field | Rule |
|---|---|
| top level | only `name`, `services`, `networks`, `volumes`, `secrets`, `configs`, `x-*` |
| service keys | known keys only; refuses `privileged`, `pid`, `ipc`, `cap_add`, `devices`, `runtime`, `sysctls`, `volumes_from`, `build` and every unknown key |
| bind mounts | source inside the target directory after resolving symlinks, no propagation. This covers the Docker socket and every host path |
| named volumes | local driver, no driver options, not external |
| networks | bridge driver; external networks allowed |
| secrets and configs | `file` inside the target directory |
| `network_mode` | `none`, `bridge` or `service:<name>` |
| `security_opt` | only `no-new-privileges` |
| `deploy` | no device reservations |
| `image` | under a prefix of `SIMPLECD_AGENT_REGISTRIES` (`postgres` counts as `docker.io/library/postgres`); an image of the deployment must carry its digest |

`SIMPLECD_AGENT_COMPOSE_ALLOW` lists services that skip the check, each pinned by its hash, for example `reverse-proxy=c00395bbd137...` from `docker compose config --hash reverse-proxy`.
Any change to the service, its image tag included, needs a new hash.
Prefer a separate Compose project that the VM's admin owns for such services.

## Checks

The target agent sends its checks at connect, after each job and every minute, without reading any secret:

| Check | Fails when |
|---|---|
| vault: read the target secret | the policy does not let it read `targets/<id>` |
| vault: read the freeze switches | Vault answers with an error; the detail names an active freeze |
| configuration | the target is missing from the server's configuration, or type, namespace, preview flag or directory differ from the installation |
| helm version, docker version, docker compose version | the tool is missing |
| kubernetes: rights in namespace, kubernetes: pod security of namespace | the target agent lacks `admin` there, or the namespace enforces no Pod Security level |
| kubernetes: create and delete preview namespaces, kubernetes 1.30 or newer, kubernetes: admission policy holds the agent to its preview namespaces | previews only |
| directory writable | Compose only |

## Install state and drift

The target agent reports what runs: for Helm the release status, revision and chart from `helm history`, and per Deployment, StatefulSet and DaemonSet the desired and ready replicas and configured images; for Compose per service the container state, health, restarts and image.
A preview target reports one state per preview namespace.
Values, environment variables, labels and annotations never leave the target.

### Drift

The target card shows drift when:

- a workload runs an image of the artifact's repositories at another digest than the last successful deployment,
- the Helm revision is ahead of the one the target agent reported at that deployment, for example after a manual `helm upgrade`,
- the release is stuck in `pending-*`.

Images of other repositories, such as a database from a chart dependency, never count.
Drift is shown, it never blocks a deploy.

## Admin > Agents

One row per target with `agent: true`: whether the target agent is connected, its host, version and last contact, and its checks.
A target agent that connected for a target the configuration does not have yet shows as "not in the configuration", so the order of configuration and installation does not matter.
The target card shows "agent ready", "agent not ready" or "agent offline", and the deploy dialog warns when the target agent is offline or a check failed.

## Updating

Update the server first, then the target agents: they accept older servers.
Raise the module's `chart_version` (or `image_tag`) and apply for Helm target agents; raise `simple_cd_agent_version` and run the playbook for Compose target agents.
Target agents never update themselves.
On a rollout or `SIGTERM` a target agent takes no new jobs and finishes the running ones.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Deploy fails with `409` "target agent offline since ..." | the target agent was not seen for 30 seconds. Check its logs; when the message names Vault, Vault does not answer |
| "target agent never connected" | the target agent never reached the server: check `SIMPLECD_AGENT_SERVER`, outbound HTTPS, the CA and the Gateway |
| Target agent log: "the server refused the identity token (401)" | the server cannot verify Vault's token: check `VAULT_ADDR` on the server and that the token's audience is `simple-cd-server` |
| Target agent log: "the Vault identity token has no valid target" | the target agent's Vault entity lacks the metadata `target`; apply the `target` module again |
| Target agent log: vault login fails | Helm: the JWT mount lacks the cluster's current signing key, or the namespace is not `simple-cd-agent-<id>`. Compose: the AppRole file lacks `role_id` or `secret_id`, or the secret-id was destroyed |
| Check "configuration" fails | the configuration and the installation disagree on type, namespace, preview flag or directory |
| "target agent did not pick up the deployment" | no run acked within 5 minutes: the target agent was busy at its slot limit or lost its stream |
| "target agent lost" | the run went quiet for 5 minutes during a job |
| "the target agent restarted during the deployment" | the target agent restarted on the same host; the target may be half deployed, deploy again |
| Job refused with a registry message | the chart or image is outside the target agent's `registries` |
| Job refused by the Compose policy | the message names the key; change the Compose file or pin the service in `SIMPLECD_AGENT_COMPOSE_ALLOW` |
| "deployments are frozen by vault secret" | a [freeze switch](vault.md#freeze-switches) exists |
| Preview namespace creation refused by `rancher.cattle.io.namespaces.create-non-kubesystem` | the target agent lacks `updatepsa` on Rancher projects; install the current `simple-cd-agent` chart |
| Admin > Agents shows the version `dev` | a development build of the target agent; release images carry the release version |
