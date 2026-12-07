---
title: Service specifications
parent: Architecture
nav_order: 2
---

# Service specifications
{: .no_toc }

Detailed views of three services from the [component diagrams](index.md#components): the provider, the service as a UML interface with its operations, and the data types it uses.
Types like `Deployment`, `Target` and `Artifact` are the classes of the [object model](data-model.md).

1. TOC
{:toc}

## Delivery Service

Provided by the Delivery API, used by the simple-cd Console and by coding agents.
Over the wire it is the JSON API described in the [HTTP API reference](../reference/api.md); `streamLog` is the Server-Sent Events stream.
Coding agents reach the same operations as tools of the [MCP endpoint](../reference/mcp.md), with stricter rules for changes.

![UML interface of the Delivery Service](uml/services/delivery-service.svg)

## Webhook Service

Provided by the Artifact Intake, called by GitHub.
Every call carries an HMAC-SHA256 signature; runs from forks and from repositories that are not projects are dropped.

![UML interface of the Webhook Service](uml/services/webhook-service.svg)

## Delivery Rules Service

Provided by the Delivery Rules inside the server, used by the Delivery API, the Artifact Intake and the Deployment Scheduler.
It is the only place that decides whether a deployment may start, and it builds the job specification the executor receives.
For a target with a target agent it refuses a deploy while the agent is offline (`409 agent_offline`) and lets auto-deploys and preview teardowns wait.

![UML interface of the Delivery Rules Service](uml/services/delivery-rules-service.svg)

## Agent Job Service

Provided by the Job Launcher together with the `/agent/v1` routes of the server, used by the simple-cd Target Agent.
The [target agent protocol](../reference/agent-protocol.md) specifies it: a Server-Sent Events stream with `target`, `job`, `cancel` and `ping` events, and `POST` requests for `report`, `ack`, `log` and `finish`, each with a Vault identity token.
