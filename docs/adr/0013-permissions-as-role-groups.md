---
title: "0013 Permissions as role groups for enforcement and display"
parent: Architecture decisions
nav_order: 13
---

# 0013 Permissions as role groups for enforcement and display

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

Platform admins and users want to see who may deploy to a target and why: which project role, which target role, and what platform-admin, locks and maintenance change.
Today `PermissionsFor` answers yes or no for one user, and the UI hides what the user cannot do, so a missing role stays invisible.
The server knows users only from the ID token at login ([ADR 0006](0006-keycloak-sessions-and-client-roles.md)), and simple-cd does not hold admin rights in the Keycloak realm.

Options for naming people:

- The Keycloak admin API needs a service account that can read every user of the realm, and resolving groups, subgroups and composite roles in simple-cd.
- A record of past logins misses everyone who never logged in and shows roles as of the last login.

## Decision

- The view shows roles, not people. Which people hold a role stays a question for Keycloak.
- `core.AccessFor(target)` describes each permission (deploy, override, maintenance) as a list of role groups: a user holds the permission when they have all roles of one group.
- `PermissionsFor` derives its answer from `AccessFor`, so enforcement and display come from the same data and cannot drift apart.
- Every target in the API carries `access`. The UI shows it on the target page and computes the roles a user is missing from `access` and the user's own roles; the server keeps enforcing every request.
- Rules that depend on state, not roles (no deploy during maintenance, the lock holder's own lock), stay in the service and appear in the UI as fixed notes.

## Consequences

- Admins and users see the roles a target needs without asking an operator, and no new data, table or Keycloak permission is needed.
- The role groups are visible to every logged-in user; they hold nothing beyond what the target `role` and the project name already reveal.
- A new kind of permission or role must be expressed as role groups; a rule that cannot be (for example one that depends on the artifact) needs its own check and its own explanation.
- The view cannot answer "may this person deploy" for someone else; that would need a later decision about a source of people.
