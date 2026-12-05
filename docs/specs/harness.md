# Project Harness

Status: **implemented** (re-scope phase 6c). A project picks a kagent Harness from a list the
operator declares. This replaces Mainloop's registered development environments: environment
registration, immutable versions, grants, project selection, watched-tag following and automatic
default bumps, the `devcontainer.json` lookup and the operator's default image are all removed.
Mainloop no longer validates images or talks to a registry; the image comes from the Harness. See
the [re-scope decisions](../../ROADMAP.md#decisions) and [Harness](../../CONTEXT.md#harness).

## Why an allowlist

kagent has no Harness list Mainloop can read: the vendored kagent client
(`server/third_party/kagentproto`) has services for Agents, Sessions, scheduled runs, checkpoints
and the runtime, and none for Harnesses. `SessionService.CreateSession` also takes an **Agent**, not
a Harness, and an Agent is an `AgentTemplate` plus a Harness
([agents and permissions](../architecture/agents-and-permissions.md#kagent-building-blocks)). A
Harness is also per runtime (Claude or Codex). So a Harness can run only through an Agent that pairs
the workspace AgentTemplate with it, one per runtime, and Mainloop has to be told those Agents.

That is the same shape as an overflow slot, which picks the `agent-overflow` Agent
([tasks](tasks.md#capacity)), and as the proposed [workspace sizes](workspace-sizes.md).

## The operator list

The operator declares the Harnesses in `WORKSPACE_HARNESSES`, a JSON list checked at startup (a bad
list fails startup). Empty or unset means no Harnesses: every project runs on its provider profile's
own workspace Agent. Each entry has:

- `name`: the name a project stores. A Kubernetes name (`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, at most
  63 characters), unique in the list.
- `agents`: per provider profile id (`claude`, `codex`), the Agent for the workspace role `agent`
  and, optionally, `agent-overflow`, each as `{namespace, name}`.

```json
[
  {
    "name": "mainloop-dev",
    "agents": {
      "claude": {
        "agent": { "namespace": "kagent", "name": "claude-workspace-mainloop-dev" }
      },
      "codex": {
        "agent": { "namespace": "kagent", "name": "codex-workspace-mainloop-dev" }
      }
    }
  }
]
```

Those Agents use the **same** `AgentTemplate` as the standard workspace Agents (`claude-workspace`,
`codex-workspace`). Keeping the template the same keeps the merge-approval mapping working, because
that mapping keys on the template name ([merge policy](merge-policy.md)).

## A project's Harness

A project's Harness is a row in `project_harnesses` (`project_id`, `harness`) holding a declared
name; no row is null. Null means the provider profile's own workspace
Agent (`claude-workspace` or `codex-workspace`) on its default Harness, which is how a project
without an environment ran before. A code task in a project with no Harness is accepted; there is no
`project_environment_required` refusal and no "Pick an environment" Needs-you item any more.

| Route                                | Behavior                                                                                        |
| ------------------------------------ | ----------------------------------------------------------------------------------------------- |
| `GET /projects/{project_id}/harness` | `ProjectHarness`: `{harness, harnesses}`, where `harnesses` is the declared names in list order |
| `PUT /projects/{project_id}/harness` | Takes `SelectHarness` `{harness}` (a declared name, or null) and returns `ProjectHarness`       |

An undeclared name is `422` with an `HTTPError` whose detail starts `unknown_harness:` and lists the
declared names. The operation ids are
`getProjectHarness` and `selectProjectHarness`. In the web app, the project's Settings has a **Harness**
section in place of the old environment section: the current Harness and a select of the declared
names plus "None" (the provider's default workspace). Saving applies to workspaces created
afterwards.

## Which sessions use it

| Session                                            | Agent                                                        |
| -------------------------------------------------- | ------------------------------------------------------------ |
| Code task (`mode: code`), base slot                | the Harness's `agent` Agent for the task's provider          |
| Code task, overflow slot                           | the Harness's `agent-overflow` Agent, else its `agent` Agent |
| Owner workspace (`POST /workspaces` for a project) | the Harness's `agent` Agent                                  |
| Project supervisor, coordination child, main       | unchanged: its role's Agent                                  |

With no Harness the table is the earlier behavior: the profile's `agent` Agent, and its
`agent-overflow` Agent on an overflow slot.

## Pinning

The Agent is resolved **once**, when the attempt or workspace is made, and recorded (`agent_ref`).
Changing a project's Harness changes only workspaces created afterwards. A running or sleeping
workspace keeps its Agent, and uncertain-create recovery and replacement reuse the recorded Agent.
To move a task to the new Harness, the owner or its supervisor retries it: the successor attempt
resolves the Harness again and gets a fresh workspace.

`CreateSession` no longer sends `development_environment`. It sends the resolved Agent, and the
image, resources and runtime come from that Agent's Harness.

## Failures

The [migration](../../server/internal/db/migrations/01195_project_harness.sql) drops the environment
tables and the pinned environments on workspaces, attempts and tasks, and adds `project_harnesses`.
No existing project gets a Harness: every project starts on its provider's own workspace Agent until
the owner picks one.

A Harness with no Agent for the task's provider, or a stored name the operator no longer declares,
fails the create with a clear message. Mainloop never falls back
to the standard Agent. An Agent that kagent does not know, or reports not ready, fails the create
the way a missing Agent always has.

## Onboarding

`project_propose` takes an optional `harness`, a declared name, instead of `environment_image` and
`environment_architecture`. It is checked when the tool is called; an undeclared name is
`[validation]` and nothing is stored. Approving sets the project's Harness. With no `harness`, the
project keeps the Harness it has (null for a new project). There is no `devcontainer.json` lookup,
no default image and no environment Needs-you item ([projects](projects.md#onboarding-proposals)).

## What infra declares

The Harnesses and Agents live in the infrastructure repository, in the `kagent` namespace, and change
through GitOps. For each project Harness:

1. One Harness per runtime (Claude and Codex), whose image is built `FROM` the upstream kagent
   harness image for that runtime, with the project's toolchain added.
2. One Agent per runtime pairing the standard workspace `AgentTemplate` with that Harness (and an
   overflow Agent if the project uses overflow slots).
3. An entry in `WORKSPACE_HARNESSES` that names those Agents.

## Pushes

The superseded [push gate](push-gate.md) no longer compares a Session's development environment
with a pinned one: this change removes the pin, and the upstream `CreateSession` change (phase 6b)
removes the rest of the comparison. A Harness Session is attested on its Agent, workspace and
runtime as before, so it keeps push authority. The push gate itself goes when the
[re-scope](../../ROADMAP.md#decisions) moves agent Git to the GitHub App installation token.

## Not in scope

- Reading the Harness list from kagent; that needs a kagent API.
- Combining a Harness with a [workspace size](workspace-sizes.md): both choose the Agent, so a
  combined choice needs one Agent per pair and is future work.
- Per-task Harnesses chosen by a supervisor.
