# Agents and permissions

This page explains which kagent Agents Mainloop runs, what each one may do, and how approvals,
delegation and delivery to production work. The [README](../../README.md#how-it-works) has the
overview diagrams. Workspaces, previews and sleep are in [Architecture](../architecture.md).

Status labels: **implemented** means the code path exists in this repository or the kagent fork;
**proven on prod** means it was observed working in production; **proposed** means it does not
exist yet.

## kagent building blocks

kagent's resources are in the `api.kagent.dev/v1alpha3` group, in namespace `kagent`.

| Resource          | Holds                                                                                                                                                        |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `AgentTemplate`   | What the agent does: instructions, a `ModelConfig` reference, tool bindings (`RemoteMCPServer`), skills, subagents.                                          |
| `Harness`         | How it runs: runtime (Claude, Codex or kagent), image, CPU and memory, `substrate.workerPoolRef`, `env`, `sessionIdleTTL`, `git.origins`, snapshot location. |
| `ModelConfig`     | Provider, model and the Secret with the provider credential.                                                                                                 |
| `RemoteMCPServer` | A tool server URL and the header kagent fills with a per-session credential.                                                                                 |
| `Agent`           | A template plus a harness. kagent compiles it into an immutable revision and reports readiness.                                                              |

The WorkerPool a harness names decides the sandbox: `kagent-default` runs gVisor, `kagent-microvm`
runs microVMs (Kata with cloud-hypervisor). Each kagent Session pins one revision and runs as one
Substrate actor. When a turn ends, or waits for input, kagent suspends the actor and snapshots its
data; the next A2A send or router connection wakes it. Processes do not survive sleep; files under
`/data` do.

## The Agents

```mermaid
flowchart LR
  subgraph main["Main thread (gVisor)"]
    mm["mainloop-main<br/>mainloop-main-codex"]
  end
  subgraph code["Code work (microVM, git)"]
    cw["claude-workspace<br/>codex-workspace"]
  end
  subgraph coord["Coordination children (microVM)"]
    cs["claude-subscription<br/>codex-subscription-https"]
  end
  subgraph ops["Infra ops (gVisor, not started by Mainloop)"]
    rs["renovate-steward"]
    at["alert-triage"]
  end

  mcp["RemoteMCPServer mainloop<br/>Mainloop MCP /mcp"]
  ma["RemoteMCPServer mainloop-merge-approval<br/>/mcp/merge-approval, requireApproval"]
  rsm["RemoteMCPServer renovate-steward"]
  atm["RemoteMCPServer alert-triage"]

  mm --> mcp
  cw --> mcp
  cw --> ma
  cs --> mcp
  rs --> rsm
  at --> atm
```

Mainloop picks an Agent by role. The settings and their defaults are in
`server/internal/config/config.go`; the role mapping is in `server/internal/providers/registry.go`.

| Role                       | Setting                                          | Default Agent                                     |
| -------------------------- | ------------------------------------------------ | ------------------------------------------------- |
| Main thread                | `KAGENT_MAIN_AGENT`, `KAGENT_MAIN_CODEX_AGENT`   | `mainloop-main`, `mainloop-main-codex`            |
| Supervisor                 | `KAGENT_SUPERVISOR_CLAUDE_AGENT`, `_CODEX_AGENT` | `claude-workspace`, `codex-workspace`             |
| Code task, owner workspace | `KAGENT_WORKSPACE_CLAUDE_AGENT`, `_CODEX_AGENT`  | `claude-workspace`, `codex-workspace`             |
| Coordination child         | `KAGENT_CLAUDE_AGENT`, `KAGENT_CODEX_AGENT`      | `claude-subscription`, `codex-subscription-https` |

A project that picks a Harness from `WORKSPACE_HARNESSES` runs its code tasks and owner workspaces on
that Harness's Agents instead: the same workspace `AgentTemplate` paired with the project's Harness
([project Harness](specs/harness.md)). Implemented.

In production (infrastructure repository, `k8s/apps/kagent/base/`):

- The main harnesses run on gVisor and the workspace and coordination harnesses on microVMs.
  Main and workspace harnesses set `sessionIdleTTL: 0s` (never expire). CPU and memory are
  deployment values that change; they are not repeated here.
- The workspace harnesses' Git read and push proxy origins pointed at Mainloop's
  `mainloop-git-read` and `mainloop-git-push` Services, which are removed. Agent Git instead needs
  the infrastructure repository's EgressPolicy `github` that injects the agent Git token for
  `github.com` and `api.github.com`; see [Agent Git](../specs/agent-git.md).
- The Claude harnesses run upstream kagent's `claude -p` process driver (since 2026-12-05; before,
  the Agent SDK driver, which the removed live view and steering needed).
- Every Mainloop Agent has the `package-registries` egress policy (npm, PyPI, the Go proxy).
- Provider credentials are subscription OAuth tokens in `ModelConfig` Secrets, owned by kagent.

## Sandboxes and permissions

There are two models, chosen by what the agent can reach.

### Coding agents: the sandbox is the boundary (implemented)

Partly superseded (2026-12-05): the MCP `ml_` bearer below is being replaced by the kagent Actor JWT; the sandbox stays the boundary, per the [safety baseline](../../ROADMAP.md#safety-baseline). See [re-scope decisions](../../ROADMAP.md#decisions). The Git read proxy and push gate are removed.

```mermaid
flowchart TB
  subgraph actor["Workspace actor (microVM)"]
    cli["Claude Code or Codex<br/>permission prompts skipped"]
  end

  subgraph ml["Mainloop"]
    mcp["MCP :8002<br/>open_pull_request, merge_pull_request,<br/>report, dev_*"]
    policy{"Project merge policy<br/>auto or approval"}
  end

  gh["GitHub<br/>default branch: ruleset"]
  you["You<br/>approval card"]

  cli -->|"git clone, push<br/>App token injected by the gateway"| gh
  cli -->|"kagent Actor JWT"| mcp
  mcp --> policy
  policy -->|auto| gh
  policy -->|approval| you
  you --> gh
```

- kagent's managed Claude profile runs the SDK with `permissionMode: "bypassPermissions"`
  (`go/harness/claude/internal/driver/sdk.go` in the kagent fork). Codex runs with native approvals
  off.
- The actor sees no GitHub credential. Git to GitHub carries a GitHub App installation token that
  Mainloop refreshes into one Secret and the gateway injects. The token can write only while every
  covered project's default branch has a ruleset requiring a pull request and status checks (or is
  explicitly exempt), so the ruleset, not Mainloop, keeps pushes off the default branch. See
  [Agent Git](../specs/agent-git.md).
- The actor reaches MCP with the Substrate Actor JWT and holds no `ml_` bearer. See
  [credentials](../specs/credentials.md).
- Merges go through `merge_pull_request`, which applies the project's merge policy (`auto` or
  `approval`) and squash-merges only when the CI checks on the exact head SHA are green. Under
  `approval` the agent calls `merge_pull_request_with_approval`, which is served alone on
  `/mcp/merge-approval` and bound with `requireApproval: true`, so kagent shows the owner an
  ordinary approval card; Mainloop relies on that card and keeps no consent record of its own.
  See [merge policy](../specs/merge-policy.md).
- Egress is the package registries, Mainloop, and GitHub (`github.com` and `api.github.com`, with
  the injected token).

### Ops agents: the model decides, the tool server says no

The infrastructure ops agents, `renovate-steward` and `alert-triage`, follow a different rule: the
session holds no service credential, and each tool server holds the credentials and refuses unsafe
actions itself.

```mermaid
flowchart LR
  subgraph actor["Ops actor (gVisor)"]
    cli["Claude Code"]
  end
  subgraph ts["Tool server (Deployment in namespace mainloop)"]
    tools["MCP tools"]
    guard{"Guards in code"}
    creds[["GitHub App key,<br/>ntfy token"]]
  end
  cli -->|"injected MCP bearer only"| tools
  tools --> guard
  guard -->|allowed| ext["GitHub, cluster reads"]
  guard -->|refused| cli
  creds -.-> ext
```

- `renovate-steward` can merge Renovate pull requests. Its `merge_pr` tool refuses in shadow mode
  (`STEWARD_SHADOW=true`: it comments decisions and never merges; whether a deployment runs in
  shadow mode is its own setting), when checks are not green, while another merge is being watched or merging is paused, when a stateful app has
  no recent backup, and on never-merge paths (the router, Talos, Argo CD, Cilium, cert-manager,
  gateways and similar). A merge is pinned to the head commit and reverted if the app goes unhealthy.
- `alert-triage` is read-only: alerts, logs, metrics and notes. It proposes fixes and makes none.
- Neither has a human approval gate today; the guards are code in the tool server.

### Proposed: an ops tier

**Proposed, not implemented.** A general `ops` agent that runs Claude Code in auto mode inside its
sandbox, with every write exposed only as an approval-gated MCP tool (`requireApproval: true`), so
reads are free and each mutation becomes an approval card in Mainloop.

## Approvals

**Implemented; proven on prod on 2026-11-12.**

```mermaid
sequenceDiagram
  participant S as Native session
  participant K as kagent
  participant ML as Mainloop
  actor You as You (web or phone)

  S->>K: tool call needs permission
  K-->>ML: A2A task input-required (tool approval request)
  ML->>ML: HITL scan records a hitl_requests row
  ML-->>You: approval card
  You->>ML: POST /hitl/{request_id}/respond
  ML->>ML: record the response
  ML->>K: A2A message on the task (tool_approval_response)
  K->>S: resume, the hook returns the answer
  S->>S: the tool runs (or is refused)
```

A permission prompt becomes the A2A task's `input-required` request. Mainloop's HITL scan
(`server/internal/hitl`) records it, the web pairs the prompt with the request by permission id and
tool call id, and the answer goes through `POST /hitl/{request_id}/respond`, which records it and
answers the A2A task (`hitl.Service.ResponseLoop`).

Two cases differ in what survives sleep:

- A protected tool call (`requireApproval`) or a question in an A2A turn is **deferred**: the turn
  ends with `tool_deferred`, kagent saves the pending input, and the actor may sleep. The answer
  resumes the session and the call runs then.
- A prompt the runner holds live (outside that boundary, under the session's permission mode) waits
  in the running process and is lost if the actor sleeps.

While a turn waits for input its delivery stays open and later messages queue behind it.
See [sessions](../specs/sessions.md).

## Delegation

**Implemented.**

```mermaid
flowchart TB
  main["Main thread<br/>depth 0"]
  sup1["Supervisor task<br/>depth 1, own workspace"]
  sup2["Supervisor task<br/>depth 1"]
  c1["Code child<br/>depth 2, own workspace + branch"]
  c2["Code child<br/>depth 2, own workspace + branch"]
  c3["Coordination child<br/>depth 2, no repository"]

  main -->|delegate| sup1
  main -->|delegate| sup2
  sup1 -->|delegate| c1
  sup1 -->|delegate| c2
  sup2 -->|delegate| c3

  c1 -. report .-> sup1
  c2 -. report .-> sup1
  c3 -. report .-> sup2
  sup1 -. report .-> main
  sup2 -. report .-> main
```

The main thread delegates to supervisors with the `delegate` MCP tool; a supervisor delegates to
its direct children; children cannot delegate. Each code task gets its own workspace, checkout and
branch. Agents send `report` (progress, completed, failed or blocked); reports travel through the
`task_event_deliveries` queue into the parent's session as an ordinary message, and blocked or
failed reports also reach the main thread. A report to a busy session waits as `queued`. The main
thread has no `report` tool; it asks you in chat. See [delegation](../specs/delegation.md) and
[tasks](../specs/tasks.md).

## Delivery to production

**Implemented.**

```mermaid
flowchart LR
  pr["PR merged<br/>to main"] --> img["images.yml<br/>backend + frontend images<br/>(amd64 and arm64, ghcr.io)"]
  img --> chart["chart job<br/>oci://ghcr.io/oldsj/charts/mainloop<br/>0.1.N, digests pinned"]
  chart --> ren["Renovate<br/>bumps targetRevision<br/>in the infrastructure repo<br/>(automerge, no PR)"]
  ren --> argo["Argo CD<br/>Application mainloop<br/>auto-sync"]
  argo --> prod["namespace mainloop"]
```

Each push to `main` that changes more than docs, Markdown or `ios/` publishes both images, tagged
with the short commit SHA, then a chart version that pins their digests. In the infrastructure repository, Renovate moves the `mainloop`
Application's chart `targetRevision` and commits straight to `main` without a pull request, and
Argo CD syncs it. Rolling back is pinning the previous chart version. See
[production rollout](../production-rollout.md).
