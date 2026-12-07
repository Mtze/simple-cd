---
title: State machines
parent: Architecture
nav_order: 4
---

# State machines

## Deployment status

![UML state machine of the deployment status](diagrams/state-deployment.svg)

Every deployment starts as `pending`: a manual deploy, an auto-deploy, a waiting auto-deploy whose slot became free, or a preview teardown inserts the row.
The unique index on target and slot allows only one pending or running deployment per slot.
The worker moves it to `running` once the executor Job or the target agent job exists.
If the job cannot start, for example because the target was removed from the configuration or its executor service account is missing, it ends as `failed` right away.
A running deployment ends as `succeeded` or `failed` from the job's result, as `failed` when the Job disappears, and as `timed_out` when Kubernetes kills it at `jobTimeout` or the worker gives up two minutes later.
For a target agent, a running deployment waits for the agent job below; the diagram shows the push path.
The three end states are final; a lock taken by the deploy stays in place in all of them.

## Target agent job

![UML state machine of a target agent job](diagrams/state-agent-job.svg)

A deployment of a target with a target agent is a row in `agent_jobs`.
The stream of the target agent claims it with a new claim id; the target agent must ack within 15 seconds, or the claim lapses and any run of the target may claim it again.
Ack and re-claim cannot both win, so no job runs twice.
The worker fails the job and with it the deployment when:

| Case | Message |
|---|---|
| not acked 5 minutes after the insert | target agent did not pick up the deployment |
| acked, and the run not seen for 5 minutes | target agent lost |
| a new run connects from the same host | the target agent restarted during the deployment |
| the target is gone from the configuration | target removed from the configuration |

Both timeouts restart after a gap of more than 30 seconds in the worker's checks, so a new leader or a server rollout fails nothing.
A `finish` after the job is done gets `410 Gone`; the server appends a line to the log and audits `agent.late_finish`, and the deployment keeps its status.

## Target status

![UML state machine of the target status](diagrams/state-target.svg)

The target status is not stored; the server computes it on every request from the target state row, the active deployments and the clock.
The choice point checks the guards in order, and the first match wins: `maintenance` before `deploying` before `locked` before `available`.
Starting a deploy, a deployment finishing, a lock being released or expiring, and switching maintenance all lead back to the choice point.
Switching maintenance on wins over every other state.
Preview targets never become `deploying` as a whole, because every pull request has its own slot, and never become `locked`, because they cannot be lockable.
