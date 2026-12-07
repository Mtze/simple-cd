---
title: Target agent protocol
parent: Reference
nav_order: 6
---

# Target agent protocol
{: .no_toc }

A [target agent](../admin/target-agents.md) talks to the server under `/agent/v1/`.
The server sends Server-Sent Events on one held stream; the target agent sends everything else as `POST`.
The types live in `internal/agentapi`.
The protocol version is part of the path.

1. TOC
{:toc}

## Authentication

- Every request carries `Authorization: Bearer <token>`, a Vault identity token from `identity/oidc/token/simple-cd-agent`.
- The server reads the issuer from `VAULT_ADDR/v1/identity/oidc/.well-known/openid-configuration` and the keys from `.../.well-known/keys`. It needs no Vault token.
- It checks signature, issuer, expiry and the audience `simple-cd-server`, and takes the target id from the claim `simple_cd_target`. A token without that claim gets `401`.
- `/agent/v1/` never reads cookies or Keycloak tokens and has no `X-Requested-With` check.
- A target agent only sees jobs of the target in its token. A job of another target answers `404`.

## Requests

| Request | Purpose | Success |
|---|---|---|
| `GET /agent/v1/stream?version=&host=&run=&slots=` | the held event stream | `200`, `text/event-stream` |
| `POST /agent/v1/report` | checks and install state, JSON `Report` | `204` |
| `POST /agent/v1/jobs/{id}/ack` | takes a claimed job, `{"claim": "..."}` | `204` |
| `POST /agent/v1/jobs/{id}/log?offset=<n>&claim=<claim>` | appends a log chunk at a byte offset, raw bytes | `204` |
| `POST /agent/v1/jobs/{id}/finish` | the result, `{"claim", "succeeded", "message", "revision"}` | `204` |

- `run` is a random id the target agent draws at process start, `host` its host name for people, `slots` the jobs it runs at once (1 to 64).
- `revision` is the Helm revision after a successful deploy. The server stores it on the deployment for drift.
- JSON bodies refuse unknown fields.
- The server answers `204 No Content` on success; the target agent accepts any `2xx`.
- `version` is the release of the target agent image. A development build sends `dev`, which a job's `minVersion` never refuses.

## Stream events

Each event has an SSE `event:` name and one JSON object as `data`.

| Event | Data | When |
|---|---|---|
| `target` | `{id, configured, type, namespace, dir, preview}` | at connect and when the configuration changes. `configured: false` while the target is missing from the configuration or has no `agent: true`; the target agent then gets no jobs |
| `job` | `{id, claim, spec, deadline, minVersion}` | a job the server claimed for this run. `spec` is the executor spec, `deadline` the time both sides stop the job |
| `cancel` | `{id}` | the server ended a running job |
| `ping` | `{jobs: [id, ...]}` | at connect and every 15 seconds: the jobs the server counts as active for this run. The target agent stops every running job missing from it |

The server closes the stream when the identity token expires (at most 15 minutes) and when it shuts down.
After a clean close the target agent reconnects at once with a fresh token; after errors it backs off from 1 to 30 seconds with jitter.
Without any event for 45 seconds the target agent treats the connection as dead.

## Jobs

1. The worker inserts a job and wakes the streams of the target through Postgres `NOTIFY`. The stream also tries to claim at connect and on every `ping`, so a lost notification only delays pickup.
2. The stream claims the oldest open job of the target while the run holds fewer jobs than its `slots`, writes a new claim id and sends `job`.
3. The target agent acks within 15 seconds. A claim without ack goes to the next claim after that. Ack and re-claim cannot both win, so no job runs twice. A target agent at its slot limit does not ack.
4. The target agent checks the job against its installation (target id, type, namespace or directory, registries, minimum version). A refused job gets a failed `finish` with the reason.
5. It runs the job, sends the log about once a second and finally `finish`. It retries log and `finish` for up to 10 minutes.

A job that is done or held by another claim answers `410 Gone`, and the target agent stops it.
A `finish` after the server failed the job also answers `410`; the server appends "the target agent reported ... after the deployment had failed" to the log and audits `agent.late_finish`.

The server fails a job itself:

| Case | Message |
|---|---|
| not acked within 5 minutes | target agent did not pick up the deployment |
| acked, and the run not seen for 5 minutes | target agent lost |
| a new run connects from the same host | the target agent restarted during the deployment, the target may be half deployed |
| the target left the configuration | target removed from the configuration |

## Presence

The replica that holds a stream updates `last_seen` every 10 seconds.
A target agent is online while `last_seen` is younger than 30 seconds.
A newer stream of the same run replaces the older one.
A deploy to a target whose target agent is offline gets `409 agent_offline`; auto-deploys and preview teardowns wait.

## Reports

The target agent sends a report at connect, after each `target` event and job, and at least every 60 seconds:

```ts
type Report = {
  run: string;
  checks: { name: string; ok: boolean; detail?: string }[];
  state: { slot: string; release?: Release; workloads?: Workload[]; error?: string }[];
};
```

`Release` comes from `helm history --max 1` (status, revision, chart, app version, updated).
`Workload` lists Deployments, StatefulSets and DaemonSets of the release, or Compose services, with desired and ready replicas, container state, health, restarts and the configured images.
Reports carry only these fields, never values, environment variables, labels or annotations.
The server keeps the last report per target and slot and computes [drift](../admin/target-agents.md#drift) from it.

## Status codes

| Status | `code` | Meaning |
|---|---|---|
| 400 | `bad_request` | invalid body or query, missing `run`, `host`, `slots` or `offset` |
| 401 | `unauthorized` | no or invalid identity token |
| 404 | `not_found` | unknown job, or a job of another target |
| 409 | `unknown_run` | a report before the run's stream connected |
| 410 | `gone` | the job is done or belongs to another claim; stop it |
| 413 | `too_large` | a log chunk over 256 KiB |
| 426 | `upgrade_required` | the target agent sent no `version`; update it |

## Limits and timings

| What | Value |
|---|---|
| report | 256 KiB |
| log chunk | 256 KiB |
| log per job | 2 MiB; the server drops chunks past it |
| ping | every 15 seconds |
| ack window | 15 seconds |
| online window | 30 seconds |
| report interval | 60 seconds |
| identity token | 15 minutes |
| pickup and lost timeouts | 5 minutes each |

The Gateway in front of the server must keep streams open for 15 minutes.
