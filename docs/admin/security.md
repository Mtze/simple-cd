---
title: Security model
parent: Administrators
nav_order: 10
---

# Security model
{: .no_toc }

simple-cd sits between source code and running systems.
This page lists what it trusts, what it checks and how it is hardened.
To report a vulnerability, follow [SECURITY.md](https://github.com/Mtze/simple-cd/blob/main/SECURITY.md).

1. TOC
{:toc}

## Trust boundaries

| Input | Trusted for | Checks |
|---|---|---|
| GitHub webhooks | which run finished | HMAC signature (`X-Hub-Signature-256`) with the App's webhook secret, compared in constant time |
| GitHub API (as the App) | repository, commit, source, PR number, files at a commit | only repositories that are projects in the target configuration |
| `deploy.json` | image digests, chart version, auto-deploy requests | strict schema, digests required, never provenance |
| `.cd.yaml` | chart, value mapping, file paths | strict schema, `oci://` charts only, paths must stay inside the repository |
| Target configuration | everything about targets | strict schema, reviewed in Git |
| Project fragments (ConfigMaps, only with `configFragments.enabled`) | one project and its targets each | the same schema and validation; never `defaults`, never a project or target id of the file or of an active fragment. Write access to ConfigMaps in the namespace of simple-cd is the right to configure targets |
| Keycloak ID token | identity and roles | signature, issuer, audience and nonce |
| Vault identity token of a target agent | which target the agent serves | signature against Vault's public keys, issuer, audience `simple-cd-server`, expiry, a non-empty `simple_cd_target` claim |
| Target agent reports and results | the install state and the result of its own target's jobs | size limits, a fixed set of fields, only jobs of the target in the token and the claim of the run |

### Forks are rejected

A workflow run whose head repository differs from the repository itself, which is the case for pull requests from forks, is ignored and recorded as `webhook.fork_rejected`.
Fork code therefore never reaches a target through simple-cd.
For private repositories, also switch off **Allow forking** in the organization.

### Provenance comes from GitHub

The repository, commit, source (`pr`, `branch`, `release`) and pull request number come from the webhook payload and the GitHub API, never from `deploy.json`.
A workflow cannot claim to be a release or another pull request.
A push counts as a release only when a tag of that name points at the commit that was built, so a branch named like an existing tag stays a branch.

### Registry prefixes

Every image and the chart must be under an allowed registry prefix of the project (`registries`).
A compromised workflow cannot point a target at an arbitrary image.
Prefixes match whole path components, and repository names must follow the OCI grammar (lowercase, no `..`), so `ghcr.io/example/../evil/app` is rejected.
The existence check only contacts registries on the allowlist, so `deploy.json` cannot make the server call other hosts.
It follows redirects only within the same host and scheme and fetches tokens only from `https` realms.

### Digest pinning

Images must be referenced by `sha256` digest; tags are not enough, because they can move.
Helm values get the digest through placeholders, Compose gets it through `.cd.env`.
Right before each deploy simple-cd checks again that the images and the chart version exist.

### Who may deploy

Roles come from Keycloak client roles, see the [permission matrix](../maintainers/index.md#permissions).
The server checks permissions on every request; the UI only hides what the user cannot do.
Locks, maintenance and the slot are checked inside one database transaction that locks the target's state row, so two requests cannot both win.
Auto-deploys need a request from the repository and a matching rule on the target, and they never override maintenance or locks.

### Coding agents

The [MCP endpoint](../reference/mcp.md) accepts only Keycloak access tokens of the MCP client, never the session cookie, so other websites cannot use it through a user's browser.
An agent has its user's roles and no more, and it cannot do everything the user can: it deploys only the plan it showed (by digest), never takes over a lock and only releases its user's own lock.
Pull request titles and logs that reach an agent can carry prompt injection; these rules hold whatever the agent was told, and Claude Code asks the user before every change.
`mcp: false` keeps agents from changing a target, for example production.

### Target agents

A [target agent](target-agents.md) runs at the target and connects out to `/agent/v1/`.
That path takes only Vault identity tokens, never cookies or Keycloak tokens, so it needs no CSRF check.
A target agent only gets jobs of the target in its token; other targets' jobs answer `404`.

The target agent trusts its installation, not the server. Before each job it checks:

- the target id from its own Vault identity and its kind (Helm or Compose),
- Helm: the namespace from its installation, or for a preview target a `pr-*` namespace; the chart reference against its own registry list,
- Compose: its own directory, every image against its registry list, and the Compose policy below,
- the freeze switches in Vault.

It passes none of its own environment to `helm`, `kubectl` or `docker compose`, and its reports carry only an allowlist of fields, never values, environment variables, labels or annotations.

**Compose policy.** The target agent resolves the Compose file with `docker compose config`, with remote includes off, and checks the resolved model against an allowlist: known top-level and service keys only (no `privileged`, `pid`, `cap_add`, `devices`, `build` and the like), bind mounts and `file` secrets only inside the target directory, local volumes without driver options, bridge networks, `network_mode` only `none`, `bridge` or `service:<name>`, `security_opt` only `no-new-privileges`, no device reservations, and images only from its registries.
It then runs exactly the checked file. An unknown key refuses the deployment.
`SIMPLECD_AGENT_COMPOSE_ALLOW` exempts whole services, each pinned by its `docker compose config --hash`.

**A stolen identity token or AppRole file** reveals that target's job specs and its Vault secret, and lets the holder claim jobs to block them or report a false result or state. It cannot start a deployment or reach other targets. Identity tokens live 15 minutes.

**A compromised server** never receives the secrets of a target with a target agent: they do not pass through it, and no Vault policy of the server covers them. It still chooses the chart, the values and the Compose file those secrets are used with, so it can still get them sent out; the checks above narrow this, they do not close it.

## Secrets

- Deployment secrets live in Vault only, one secret per target at `secret/simple-cd/targets/<id>`. The server's Vault token reads only `secret/simple-cd/server`, and the server refuses to start when it could read a target's secret.
- Each reader has a policy for its own path: an executor Job runs as the service account named like its target, a target agent has a Vault entity with its target in the metadata. See [Vault](vault.md#policies).
- Secrets are written to an in-memory directory with mode `0600` and never reach etcd: the job spec contains no secret paths and no values.
- Freeze switches in Vault stop deployments without the server, see [Vault](vault.md#freeze-switches).
- The snapshot used for the confirmation diff excludes Vault values.
- Error messages name missing keys but never print secret content.
- The server's own secrets (database URL, OIDC client secret, GitHub App key, webhook secret, registry credentials) come from Vault at `secret/simple-cd/server`, read once at start; no Kubernetes Secret holds them.
- Every audit event is also printed as a JSON line on the server's stdout, so a log collector keeps a copy the database cannot erase. Target agents log every job on their own stdout.

## Sessions and browser

- Login uses the authorization code flow with PKCE (`S256`), a one-time `state` and a `nonce`.
  They live in a login cookie (`HttpOnly`, 10 minutes) of the browser that started the login, so a callback URL from someone else's login is refused and anonymous login requests store nothing on the server.
- Only users with at least one client role of simple-cd may log in, see [Keycloak](keycloak.md#roles). The names `system`, `auto-deploy` and `github` are reserved for the server's own audit entries and refused at login.
- The `return` target after login only accepts local paths, so the login cannot redirect elsewhere. Control characters and backslashes are refused.
- Sessions live in Postgres, stored under the SHA-256 hash of the cookie value; a database leak does not reveal usable cookies. They expire after `SIMPLECD_SESSION_TTL` (default 4 hours).
- The session cookie is `HttpOnly`, `SameSite=Lax` and, with an `https://` base URL, `Secure` with the `__Host-` prefix.
- Logout deletes the session and ends the Keycloak session (RP-initiated logout).
- The Keycloak refresh token lives only in a second cookie, `simplecd_refresh`, with the same attributes; the server never stores it. Using it needs that cookie and the client secret.
- Every `SIMPLECD_ROLE_REFRESH` (default 5 minutes) the server refreshes the roles of a session with it. When Keycloak rejects the refresh, the cookie is missing, the subject differs or no client role is left, the session ends. When Keycloak is unreachable, the session keeps its roles until the next try.
- Log streams normalize carriage returns, so log output cannot forge stream events.
- **CSRF:** every `POST`, `PUT` and `DELETE` needs the header `X-Requested-With: simple-cd`, which browsers cannot send cross-site without CORS (simple-cd never allows CORS), and a present `Origin` header must match the base URL.
- **Security headers:** a strict Content Security Policy (`default-src 'self'`, no inline scripts, `frame-ancestors 'none'`, `object-src 'none'`, `base-uri 'none'`, `form-action 'self'`), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin`, `Cross-Origin-Opener-Policy: same-origin`, a restrictive `Permissions-Policy`, and HSTS with an `https://` base URL.
- API responses carry `Cache-Control: no-store`.
- Request bodies are limited (64 KiB for the API, 5 MiB for webhooks), downloads from GitHub to 1 MiB.

## Executor Job hardening

Each deployment runs in its own Job:

- `backoffLimit: 0` (no retries), `activeDeadlineSeconds` set to the job timeout, removed one hour after it finishes,
- runs as uid and gid 10001, `runAsNonRoot`, `RuntimeDefault` seccomp profile,
- `allowPrivilegeEscalation: false`, read-only root filesystem, all capabilities dropped,
- writable only `/secrets` (memory, 16 MiB) and `/tmp` (1 GiB),
- memory limit 512 MiB,
- runs in `simple-cd-executors` as the service account named like its target; that account has no Kubernetes permissions, its token only serves the Vault login.

The server's own service account may only manage Jobs, read pods and logs and get service accounts in `simple-cd-executors`.
Push targets need `defaults.push` or a project's `push: true`, so a server cannot start Jobs for targets that run through target agents.

## SSH

- `known_hosts` is required for Compose targets and for SSH Git URLs; `StrictHostKeyChecking=yes` and `BatchMode=yes` are always set. There is no trust on first use.
- Ansible runs with `ANSIBLE_HOST_KEY_CHECKING=True`.
- Host names, directories, user names and environment variable names are checked against strict patterns before they reach a remote shell, and values are quoted.

## Kubernetes targets

- A Helm target agent runs in its own namespace `simple-cd-agent-<id>` (Pod Security `restricted`) with `admin` in the target namespace only. Nothing deployed into the target namespace can start a pod with the agent's service account and take its Vault identity.
- A preview target agent gets no cluster-wide `admin`. It creates `pr-*` namespaces with its own labels, binds itself to `admin` there, and a `ValidatingAdmissionPolicy` holds it to its own preview namespaces. On Rancher it also needs `updatepsa` on projects, because Rancher's webhook refuses Pod Security labels otherwise; the admission policy still keeps it in its own namespaces. It proves the policy with a dry-run RoleBinding before it takes preview jobs. Needs Kubernetes 1.30.
- Target namespaces should enforce a Pod Security level; the `target` module sets `baseline` and warns on `restricted`.
- Push Helm targets use a kubeconfig with `admin` in one namespace. Push preview targets need wider rights; run them in a separate cluster without production workloads, see [target clusters](target-clusters.md#preview-clusters).
- simple-cd never adopts or deletes a namespace that lacks its labels `cd/managed=true`, `cd/target` and `cd/pr`.

## Known limits

- The server creates the executor Jobs and picks their service account, so a compromised server can still read push targets' secrets through Jobs. Prefer target agents.
- With Ansible `source: repo` the playbook comes from the application repository and runs inside the Job, so everyone who can get a commit deployed to such a target can read that target's secret. Use an external Git source that only operators can push to unless you trust all developers of the project that far, see [Ansible](ansible.md#playbook-source).
- Several Compose target agents on one VM do not protect each other: each has the Docker socket, which is root on the VM, and can read the other agents' AppRole files.
- Jobs of one target agent (several previews at once) share one pod. Secrets, `HOME` and registry logins stay per job.
- Whoever applies the Terraform modules holds admin rights on simple-cd's objects in Vault, on the target clusters and on the configuration at once. Protect the state and the pipeline like the configuration repository.
- With `configFragments.enabled` the server may list and patch every ConfigMap in its own namespace, including the one that holds the configuration file. Kubernetes RBAC cannot narrow that to labelled ConfigMaps.
- The chart's NetworkPolicy for the server pod is off by default (`networkPolicy.enabled`), because its egress rules depend on where Postgres, Keycloak, Vault, GitHub and the registries are; turn it on with those rules.
- Role changes and disabled users take effect within `SIMPLECD_ROLE_REFRESH` (default 5 minutes); during a Keycloak outage the old roles stay valid until the session expires (`SIMPLECD_SESSION_TTL`, default 4 hours). To lock someone out at once, remove the role in Keycloak and delete their sessions: `DELETE FROM sessions WHERE username = '<name>';`.
- Webhook processing happens in memory after the `202` answer; a crash in between loses the event until it is redelivered.
- Locks coordinate people; they are not an access control.
- `SIMPLECD_REGISTRY_CHECK=off`, `SIMPLECD_REGISTRY_PLAIN_HTTP` and `SIMPLECD_RUNNER=process` are for local development and tests only. The process runner refuses to start with an `https://` base URL.
- The log stream of a pending deployment polls the database once per second per open stream, without a limit per user.
