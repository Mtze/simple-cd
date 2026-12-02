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

To try it against a local stack, start it with `make dev-up dev-seed web run`, connect to `http://127.0.0.1:8080/mcp` the same way and log in as `alice` with the password `dev`.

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

## Workflows

The agent works best when it combines simple-cd with your repository: it reads why something failed in simple-cd and fixes the cause in your code.
It has no live updates, so it checks `get_deployment` again until a deployment finishes.

### Deploy your pull request to a test system

> Deploy the build of my pull request #42 to demo-test and tell me when it runs.

1. The agent finds the artifact with `list_artifacts` and plans with `plan_deployment`.
2. It shows you the readiness and the configuration diff. When the target is locked by someone else, it tells you who holds it and until when; ask them or pick another target.
3. Claude Code asks you before `deploy` and shows the target, the commit, the ref and the plan digest. Check them and confirm.
4. The agent follows the deployment with `get_deployment` and reads the log with `get_deployment_log` if it fails.

On a target with locks, your deploy takes the lock like in the UI. When you are done testing, ask the agent to release it.

### Find out why a build cannot be deployed

> Why can't the newest main build of example/demo go to demo-test?

The agent reads the reasons from `get_artifact` or `plan_deployment`, for example a missing image in the registry or a placeholder without a value.
Because it also sees your `.cd.yaml` and workflow, it can fix the cause and tell you what to push.
[Troubleshooting](troubleshooting.md) lists every reason.

### Debug a failed deployment

> The last deployment to demo-test failed. Find out why and fix it.

The agent reads the end of the log (`get_deployment_log`, up to 2000 lines), compares it with your chart, Compose file or playbook and proposes a fix.
After the new build, it plans and deploys again, with your confirmation.

### Compare test and production before a release

> What runs on demo-test and demo-prod, and which commits are only on test?

The agent reads both targets with `get_target`, takes the commits of their current deployments and compares them with `git log` in your checkout.
It can read production even when the target has `mcp: false`.

### Finish testing on a shared target

> Release my lock on demo-test.

`release_lock` releases only your own lock and asks you first.
Maintainers can also ask the agent to switch maintenance on or off with a reason.

## Set up a repository for the agent

Claude Code asks before every tool call by default.
To let it read without asking, allow the read tools in the repository's `.claude/settings.json`; the name before the tool (`simple-cd`) is the name you gave in `claude mcp add`:

```json
{
  "permissions": {
    "allow": [
      "mcp__simple-cd__whoami",
      "mcp__simple-cd__list_projects",
      "mcp__simple-cd__get_project",
      "mcp__simple-cd__list_artifacts",
      "mcp__simple-cd__get_artifact",
      "mcp__simple-cd__get_target",
      "mcp__simple-cd__plan_deployment",
      "mcp__simple-cd__get_deployment",
      "mcp__simple-cd__get_deployment_log"
    ]
  }
}
```

`deploy`, `release_lock` and `set_maintenance` ask you every time, even when you allow them.

Tell the agent how your project deploys, for example in `CLAUDE.md`:

```markdown
## Deployments

This repository deploys with simple-cd (MCP server `simple-cd`, project `example/demo`).
- Test builds go to `demo-test`. Never deploy to `demo-prod` from here.
- Show me the plan diff before you deploy.
- After a deploy, check `get_deployment` until it finishes and read the log when it fails.
```

These lines guide the agent but enforce nothing.
To keep agents off a target for sure, ask your platform admin to set `mcp: false` on it.

## What leaves simple-cd

Whatever the agent reads goes to the model provider of your agent: artifact lists, diffs and deployment logs.
That is the same as copying them into a chat.
Diffs never contain secrets from Vault, but a log can contain anything the deployment printed, so keep secrets out of your chart notes, Compose output and Ansible tasks (`no_log: true`).
