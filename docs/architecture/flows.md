---
title: Flows
parent: Architecture
nav_order: 3
---

# Flows
{: .no_toc }

1. TOC
{:toc}

## Artifact ingestion

![UML sequence diagram of artifact ingestion](diagrams/seq-ingest.svg)

GitHub sends a `workflow_run` webhook when a run completes.
The api component checks the HMAC signature, answers `202` at once and hands the event to ingest in the background.
Ingest ignores runs that did not succeed, repositories that are not projects, and runs from forks (recorded as `webhook.fork_rejected`).
It downloads `deploy.json` from the run's `cd-deploy` artifact; runs without that artifact are ignored.
The source comes from GitHub: `pull_request` runs are `pr` (the PR number from the payload, or from the commit's open pull requests), `release` runs and tag pushes are `release`, everything else is `branch`.
Ingest then reads `.cd.yaml` and the files it names at the commit, checks every image digest and the chart version in the registry, and stores the artifact.
Parse errors and missing images become reasons on the artifact instead of dropping it.
When the stored run is newer than the incoming one, nothing changes; otherwise core starts the requested auto-deploys.

## Manual deploy with confirmation and lock

![UML sequence diagram of a manual deploy](diagrams/seq-deploy.svg)

The deploy dialog first asks for a plan, which computes readiness, the diff against the last successful deployment, the lock situation and a digest of the plan without changing anything.
On **Deploy**, the dialog sends the digest; core checks permissions, readiness, the registry and the diff again.
If someone deployed to the slot since the plan, the digest no longer matches and core answers `409 plan_changed` with the new diff and digest.
Coding agents deploy the same way through the [MCP endpoint](../reference/mcp.md).
Then one transaction locks the target's state row (`SELECT ... FOR UPDATE`), rejects maintenance and foreign locks, inserts the pending deployment (the unique index on target and slot rejects a busy slot) and takes or extends the lock.
Core refuses a deploy with `409 agent_offline` when the target agent of the target was not seen for 30 seconds.
The worker on the leader replica picks the pending row up within two seconds, marks the deployment running and creates a GitHub deployment.
From there the path depends on the target:

- **Push target:** the worker creates the Job in `simple-cd-executors` as the service account named like the target. The executor logs in to Vault, checks the freeze switches, reads `secret/simple-cd/targets/<id>` and runs Helm. The api component follows the pod log.
- **Target agent:** `runner.Switch` hands the job to `runner.Agent`, which inserts a row into `agent_jobs` and sends a `pg_notify`. The replica that holds the target agent's stream claims the oldest open job of the target, on the notify or at the next ping within 15 seconds, and sends a `job` event. The target agent acks within 15 seconds, checks the job against its own installation, reads the freeze switches and its target's secret from Vault and runs the executor in its own process. It posts the log in chunks to `agent_log`, which the api component polls for the browser, and ends with `finish`, which records the result and the Helm revision.

The [target agent job states](states.md#target-agent-job) show how a lost, restarted or removed target agent fails the deployment.
When the Job or the target agent job ends, the worker stores the status and the log and sets the GitHub deployment status.

## Preview lifecycle

![UML activity diagram of the preview lifecycle](diagrams/act-preview.svg)

A preview starts with an auto-deploy (or a click) for a pull request artifact on a preview target.
The slot is the pair of target and pull request; if it is busy, the artifact waits, and a newer push replaces a waiting one.
Each deploy marks the preview active and sets its expiry to now plus `previewTTL`; a successful deploy resets it again.
The executor creates the namespace `pr-<repo>-<pr>` with the labels `cd/managed`, `cd/target` and `cd/pr`, and refuses to use an existing namespace without them.
When the pull request closes, simple-cd hides its artifacts and schedules the teardown; if a deployment still runs in the slot, it expires the preview so the worker retries.
When the TTL runs out, the worker schedules the teardown itself.
The teardown checks the labels again, removes the release and the namespace, and marks the GitHub deployment inactive.
A failed teardown sets the preview back to active with an expiry 10 minutes later, so it is retried.
