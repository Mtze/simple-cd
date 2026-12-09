---
name: security-invariants
description: Checklist of the security properties of simple-cd (from the audit of 2026-11-20, extended for target agents) to review a change that touches login, sessions, webhooks, GitHub provenance, registries, deploy.json or .cd.yaml parsing, Vault, the executor, target agents, the Helm charts, the Terraform modules or API authorization. Use before finishing such a change or when asked for a security review.
---

# Security invariants

Go through every item the change touches. For each one, point to the code or test that keeps it, or fix the change. A broken invariant needs a test that fails without the fix.

## Trust in repository content

Attacker model: a **developer** can push any branch of a project repository, run workflows and write any `deploy.json`, `.cd.yaml`, values file, Compose file or playbook. They may have no simple-cd account.

- [ ] Repository, commit, source (`pr`, `branch`, `release`) and PR number come from the signed webhook and the GitHub API, never from `deploy.json` (`internal/ingest`).
- [ ] A push is a `release` only when `TagCommit` of the branch name equals the built commit. Branches may share names with tags.
- [ ] Runs from forks are rejected (`webhook.fork_rejected`).
- [ ] No host from `deploy.json` or `.cd.yaml` is contacted before `repoconfig.AllowedBy` accepted it. Registry redirects stay on the same host and scheme; token realms are https (or a listed plain-http test host).
- [ ] Image and chart repositories match `repositoryPattern` (OCI grammar, no `..`); allowlist prefixes match whole path components.
- [ ] Paths from `.cd.yaml` stay inside the repository (`safeRepoPath`); refs and paths passed to `git` cannot start with `-`.
- [ ] Hosts, users, directories and env names that reach a remote shell match strict patterns and values are quoted.
- [ ] Auto-deploy needs both the request in `deploy.json` and a matching rule on the target; it never overrides maintenance or locks.

## Secrets

- [ ] The server's Vault role reads only `secret/simple-cd/server`; at start it checks `sys/capabilities-self` on `targets/x` and every configured target and refuses to start unless each answer is exactly `deny` (a root token too).
- [ ] The server never reads deployment secrets; only the executor Job or the target agent of a target reads them from Vault. The job spec contains no secret paths and no values; the reader derives `targets/<id>` from its own identity.
- [ ] Every reader has exactly one target path: executor Jobs through the service account named like the target (policy template on `service_account_name`), target agents through the entity metadata `target`. No reader policy grants `list`. The target id `default` stays refused.
- [ ] Freeze switches (`_freeze` global and per target) are read before every job; only a 404 with an empty `errors` list counts as no freeze.
- [ ] Secrets are written with mode 0600 to the in-memory volume; errors name keys, never values; the diff snapshot excludes Vault values.
- [ ] Code that runs inside a Job and comes from a repository (Ansible `source: repo`) can read that target's secret. Do not widen this; document it where it applies.
- [ ] Push targets (`push: true`, Ansible) need `defaults.push` or the project's `push: true`.
- [ ] The process runner (local development) refuses an https base URL, because it hands the server's environment to the executor.

## Login and sessions

- [ ] Login state (state, PKCE verifier, nonce, return) lives only in the per-login cookie `simplecd_login-<state prefix>` and must match the `state` Keycloak sends back.
- [ ] `safeReturn` only returns local paths: no scheme or host, no control characters, no backslash, nothing under `/auth/`.
- [ ] A login without a client role, or with a reserved name (`system`, `auto-deploy`, `github`), gets 403.
- [ ] Session cookies are `HttpOnly`, `SameSite=Lax`, and `__Host-` plus `Secure` with an https base URL; the database stores only the SHA-256 of the session id.
- [ ] The refresh token lives only in the `simplecd_refresh` cookie, never in the database. A due role refresh ends the session when Keycloak answers `invalid_grant`, the cookie is missing, `sub` differs or no client role is left; only an unreachable Keycloak keeps the old roles.

## API and browser

- [ ] Every state-changing route checks the role on the server (`core.PermissionsFor`); the UI hiding a button is not a check.
- [ ] `POST`, `PUT`, `DELETE` require `X-Requested-With: simple-cd` and a matching `Origin`; no CORS headers.
- [ ] Request bodies are decoded with unknown fields rejected; actor, target and slot never come from the body.
- [ ] Decisions about one target (lock, maintenance, slot) happen in one transaction after `LockTargetState`.
- [ ] SSE output normalizes `\r` and `\r\n`, so log text cannot start new fields.
- [ ] The UI renders no HTML from data (`dangerouslySetInnerHTML` stays unused) and loads no inline scripts, so the strict CSP keeps working.
- [ ] Body and download limits stay in place (API 64 KiB, webhooks 5 MiB, GitHub files 1 MiB, logs 2 MiB).

## MCP endpoint

- [ ] `/mcp` takes only `Authorization: Bearer`, never the session cookie, and answers `404` while `SIMPLECD_MCP_CLIENT_ID` is empty.
- [ ] `BearerUser` checks signature, issuer, expiry and audience, and requires `azp` = the MCP client and `typ` = `Bearer`, so an ID token of the browser login is refused; the login refusals (no client role, reserved name) apply too.
- [ ] A foreign `Origin` on `/mcp` gets `403`.
- [ ] Read tools go through the API routes, so they see exactly what the UI sees; state-changing tools call `core` with the same role checks.
- [ ] `deploy` needs a plan digest that still matches and the artifact's `sha` and `refName`; it never sends `override`. `release_lock` releases only the caller's own lock. `mcp: false` on a target refuses all three state-changing tools.
- [ ] State-changing tools carry `anthropic/requiresUserInteraction`, set `actorDetail: "via MCP"` on deployments and write `mcp.call` to the audit log; no tool argument can set the actor.

## Target agents

- [ ] `/agent/v1/` takes only Vault identity tokens: signature against Vault's keys, issuer from Vault's discovery document, audience `simple-cd-server`, expiry, a non-empty `simple_cd_target`. Never cookies or Keycloak tokens, so it is exempt from the `X-Requested-With` check like `/mcp`.
- [ ] A target agent only sees and changes jobs of the target in its token and with the claim of its run; a job of another target answers `404`, a done or foreign claim `410`.
- [ ] The target agent checks every job against its installation, not the spec: target id from its Vault identity, kind, namespace or directory, minimum version, chart and images against `SIMPLECD_AGENT_REGISTRIES`, and for previews labels it sets itself.
- [ ] The Compose policy stays an allowlist on the resolved model (`docker compose config`, remote includes off): bind mounts and `file` secrets inside `dir`, no host access keys, and `up` runs exactly the checked `.cd.resolved.json`. Exceptions pin a whole service by its config hash.
- [ ] The target agent passes none of its own environment to `helm`, `kubectl` or `docker compose` (`executor.BaseEnv`), and reports carry only the `agentapi` allowlist, never values, environment variables, labels or annotations.
- [ ] A Helm target agent runs outside its target namespace with `admin` only there; a preview agent has no cluster-wide `admin` and takes preview jobs only while its admission policy refuses a dry-run RoleBinding in its own namespace.
- [ ] Report, log chunk and log limits (256 KiB, 256 KiB, 2 MiB) stay in place.
- [ ] Terraform state holds no secret values and no AppRole secret-ids.

## Supply chain

- [ ] GitHub Actions are pinned to commit SHAs; inputs reach `run:` steps through environment variables.
- [ ] New downloads in Dockerfiles are pinned and checksum-verified.
- [ ] New dependencies are justified (the project keeps them few) and free of known advisories.

Record anything that stays open in `docs/admin/security.md` under "Known limits".
