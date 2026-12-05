---
title: "Plan: who may deploy to a target"
nav_exclude: true
---

# Plan: who may deploy to a target

Implements [ADR 0013](../adr/0013-permissions-as-role-groups.md).
Status: planned and grilled, nothing built yet (2026-12-02).
Comes after the [role refresh](role-refresh.md), whose interval the Access section shows.

## Decisions

From the discussion:

- The view shows **roles only**, no people. Everything comes from the target configuration: no migration, no Keycloak admin API, no record of logins.
- It answers per **target**, not per artifact. Whether an artifact can go to a target is readiness, which the deploy plan already shows.
- It appears as a section **Access** on every target page, for every logged-in user. Nothing in it is secret: the target `role` is already part of every target response, and the project roles follow from the project name.
- A user who may not deploy sees **which role is missing** instead of a control that just disappears.

From the grilling:

1. Auto-deploy is part of the answer to "who deploys here": the Access section shows a line from `target.autoDeploy` ("builds from branch `main`" or "off"), with the same state notes. No server change, the field is already in every target response.
2. Users without a project role (viewers) still get no **Deploy** button; the Access section tells them what they would need.
3. Roles in the session can lag behind Keycloak. The role refresh ([ADR 0014](../adr/0014-role-refresh-with-refresh-token-cookie.md)) fixes that in its own pull request first; the Access section then says "Role changes apply within 5 minutes" with the interval from `/api/me` (`roleRefreshSeconds`), or "Roles are read at login" when refresh is off.
4. Delivery: after the MCP change is committed and after the role refresh, as its own pull request.

Out of scope: named people, "why can user X not deploy" for admins (needs people), preview rights beyond what follows from deploy, Keycloak changes.

## Rules as role groups

`core` describes each permission of a target as a list of role groups.
A user holds the permission when they have every role of at least one group.

For a target of project `org/app` with `role: deploy:app-prod`:

| Permission | Groups |
|---|---|
| deploy | `[platform-admin]`, `[project:org/app:developer, deploy:app-prod]`, `[project:org/app:maintainer, deploy:app-prod]` |
| override | `[platform-admin]`, `[project:org/app:maintainer, deploy:app-prod]` |
| maintenance | `[platform-admin]`, `[project:org/app:maintainer]` |

Without a target `role`, the groups lose `deploy:app-prod`.
Maintenance never needs the target role, as today.

State is not a role, so the view states it as fixed text next to the groups:

- Nobody deploys while the target is in maintenance, platform admins included.
- On a lockable target, the lock holder may deploy again and release the lock; others need **override** to take it over.

## Steps

### 1. `core`

- `type Access struct { Deploy, Override, Maintenance [][]string }` with JSON names `deploy`, `override`, `maintenance`.
- `func AccessFor(t config.Target) Access` builds the groups with `ProjectRoleName` (lowercase project, as today).
- `func (u User) HasAll(group []string) bool` and `func (u User) Holds(groups [][]string) bool`.
- `PermissionsFor` becomes `Permissions{Deploy: u.Holds(a.Deploy), Override: u.Holds(a.Override), Maintenance: u.Holds(a.Maintenance)}` with `a := AccessFor(t)`. The signature stays, so every caller (`service.go`, `views.go`, the planned MCP tools) keeps working.
- Tests: `TestPermissions` stays unchanged as the check that behaviour did not move. New cases there: maintainer with the target role gets override on a protected target; a role with different case in the project name. New `TestAccessFor` for a target with and without `role`.

### 2. API

- `targetView` gets `Access core.Access \`json:"access"\``, filled with `core.AccessFor(t)`. It appears wherever a target appears (project list, project, target).
- No new route, no change to `permissions`.
- Docs: `docs/reference/api.md` (Target type and the note on `permissions`), `web/src/api/types.ts` (`Access`, `Target.access`).

### 3. UI

- `web/src/lib/access.ts`: `missingRoles(groups, roles)` returns the roles of the group with the fewest missing ones (empty when the user holds the permission). This is set arithmetic only; the server still decides. Vitest covers: holds a group, one role missing, nothing held, ties pick the first group.
- Target page: new section **Access** below the target card. One row per permission with its groups written as `project:org/app:developer + deploy:app-prod`, or-joined, a row for auto-deploy from `target.autoDeploy`, plus the two state notes (maintenance blocks auto-deploys too; a held lock makes them wait). Roles the current user holds are marked. When the user lacks a permission, a line says how fast role changes arrive (`roleRefreshSeconds` from `/api/me`).
- Deploy menu on the project page: when the user has a project role (or is a platform admin), the menu lists every target; a target the user may not deploy to is disabled and says `needs deploy:app-prod`. Viewers without a project role still get no **Deploy** button, so read-only users see no button that never works; the Access section tells them what they would need.
- Deploy dialog: the warning "You do not have permission" names the missing roles.
- Target card: lock override and maintenance controls stay hidden without the permission; the Access section explains them.

### 4. Docs and changelog

- `docs/users/deploying.md` and `docs/users/troubleshooting.md`: the Access section and the disabled menu entries replace "the button is missing".
- `docs/maintainers/index.md`: point from the permission matrix to the Access section.
- `docs/admin/keycloak.md`: the Access section shows which roles a target needs.
- `docs/contributors/codebase.md`: `AccessFor` next to `PermissionsFor`.
- `CHANGELOG.md`, Unreleased, Added: the Access section and the missing role in the deploy menu and dialog.
- Screenshots of the target page with the `screenshots` skill, after the open screenshot changes in the checkout are settled.

### 5. Verify

`verify-change` skill with the dev Postgres, so the `core` and `api` tests run instead of being skipped.
The `security-invariants` skill for the API change: `access` only adds data from the configuration that every logged-in user can already derive, and no route changes its role check.

## Risks

- `access` makes every target response a bit larger; with tens of targets per project this stays small.
- The MCP plan ([ADR 0012](../adr/0012-mcp-endpoint-with-keycloak-bearer-tokens.md)) calls `PermissionsFor` from its tools. The signature stays, so both changes merge without conflict; a later MCP read tool could return `access` as well.
