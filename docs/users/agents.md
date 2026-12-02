---
title: Using a coding agent
parent: Users
nav_order: 4
---

# Using a coding agent
{: .no_toc }

A coding agent such as Claude Code can use simple-cd for you: list builds, check why one is not deployable, read a failed deployment's log, and deploy after you confirm.
It connects through the [MCP endpoint](../reference/mcp.md) and acts with your Keycloak account and your roles, never with more.

1. TOC
{:toc}

## Connect Claude Code

Your platform admin turns the endpoint on and tells you the client ID, usually `simple-cd-mcp`.

```sh
claude mcp add --transport http --client-id simple-cd-mcp --callback-port 8976 simple-cd https://cd.example.org/mcp
```

Then run `/mcp` in Claude Code, pick `simple-cd` and log in to Keycloak in the browser, or run `claude mcp login simple-cd` in the shell.
Claude Code keeps the token and renews it.

Other MCP clients work the same way: give them the URL `https://cd.example.org/mcp` and the client ID, and ask your admin to add the client's redirect URI to the Keycloak client.

## What the agent can do

Ask in plain words, for example:

- "Which artifacts of example/demo can go to demo-test?"
- "Why did the last deployment to demo-prod fail?"
- "Deploy the newest main build of example/demo to demo-test."

To deploy, the agent plans first and shows you the diff of the configuration.
Claude Code then asks you before the deploy, naming the target, the commit and the ref.
If someone deployed to the target in between, the deploy fails and the agent shows you the new diff.

The agent cannot take over someone else's lock and can only release your own lock; use the UI for that.
Targets with `mcp: false` refuse deploys through an agent.
Deployments started by an agent show up as `you (via MCP)` in the history.

## What leaves simple-cd

Whatever the agent reads goes to the model provider of your agent: artifact lists, diffs and deployment logs.
That is the same as copying them into a chat.
Diffs never contain secrets from Vault, but a log can contain anything the deployment printed, so keep secrets out of your chart notes, Compose output and Ansible tasks (`no_log: true`).
