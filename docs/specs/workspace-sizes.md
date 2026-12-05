# Workspace sizes

Status: **proposed**. Nothing on this page is built. Today a code workspace runs on its provider's
workspace Agent (`claude-workspace`, `codex-workspace`), or on its project's [Harness](harness.md)
Agent, so a project gets a different VM only by having its own Harness, and
`project_propose`'s `workspace_size` is recorded on the approval card but not applied
([projects](projects.md#onboarding-proposals)).

Measured on 2026-11-30 inside a task workspace on the production microVM pool: 2 CPUs and
`MemTotal` 2,036,088 kB (1,988 MiB). That is a Kata guest at its default size with no memory added
for the container. Building Mainloop itself (`go build`, `go test`, `go run`, `sqlc`) exhausts it
and freezes the VM, so some projects need a bigger workspace than others.

## What kagent offers

kagent's `SessionService.CreateSession` (`server/third_party/kagentproto/kagent/api/v1/sessions.proto`)
takes an Agent reference, a request id, a name, a Git workspace, credentials, a development image
and dotfiles. It has **no CPU, memory or size field**. A session's resources come from the
`Harness` of the Agent it names (CPU, memory and the Substrate `workerPoolRef`), which lives in the
infrastructure repository and is changed through GitOps
([agents and permissions](../architecture/agents-and-permissions.md#kagent-building-blocks)).

So Mainloop picks a size by picking an Agent, the same way an overflow slot already picks the
`agent-overflow` Agent ([tasks](tasks.md#capacity)). It does not ask kagent for a size, and needs no
kagent change. Each larger size is one more Agent per provider: the **same** `AgentTemplate` as the
standard workspace Agent, paired with a Harness that sets more CPU and memory. Keeping the template
the same keeps the merge-approval mapping working, because that mapping keys on the template name
([merge policy](merge-policy.md)). Supervisors run on the standard workspace Agents too (`KAGENT_SUPERVISOR_*_AGENT`
defaults to them), so changing the standard Harness changes supervisors as well; a larger size
never does.

## Sizes are an operator list

The operator declares the sizes in `WORKSPACE_SIZES`, a validated JSON list. Each entry has:

- `name`: a lowercase slug (`^[a-z][a-z0-9-]{0,39}$`), unique.
- `label`: what the owner sees, for example `4 CPU, 8 GB`. Mainloop does not measure or enforce it;
  the Harness is the truth, and the label must be kept in step with it by whoever changes either.
- `agents`: per provider profile id, the Agent for the workspace role `agent` (code tasks and owner
  workspaces), and optionally `agent-overflow` for a code task given an overflow slot.

```json
[
  { "name": "standard", "label": "2 CPU, 2 GB" },
  {
    "name": "large",
    "label": "4 CPU, 8 GB",
    "agents": {
      "claude": {
        "agent": { "namespace": "kagent", "name": "claude-workspace-large" }
      },
      "codex": {
        "agent": { "namespace": "kagent", "name": "codex-workspace-large" }
      }
    }
  }
]
```

Rules, checked at startup (a bad list fails startup, like `PROVIDER_PROFILES`):

- `standard` always exists and has no `agents`: it is the provider profile's own Agents, so an
  installation that sets nothing behaves exactly as today. An empty `WORKSPACE_SIZES` means the one
  size `standard`.
- `WORKSPACE_DEFAULT_SIZE` (default `standard`) must name an entry.
- Every other size names an `agent` Agent for every enabled profile that has an `agent` role, or the
  list is refused. A size never silently falls back to the standard Agent.
- The list is the cap. There is no free-form CPU or memory value anywhere in the API: an owner can
  pick only a size the operator declared and the cluster has a Harness for.

## Where a size is set

**Per project.** `projects.workspace_size` names a size, or is null for the operator default. It
is a property of the project's workload (what its build needs).

**Sizes and Harnesses.** A project already picks a [Harness](harness.md), and a size and a Harness
both choose the code workspace's Agent. The first version of sizes applies only to projects with no
Harness. Combining them (a size per Harness, so one Agent per Harness, size and provider) is future
work; until then a project on a Harness gets its CPU and memory from that Harness.

**Which wins.** The project's size, else `WORKSPACE_DEFAULT_SIZE`. Nothing else sets it in the
first version: not a task, not a supervisor, not the Harness.

## Which workspaces are sized

| Session                                      | Sized | Agent                                                          |
| -------------------------------------------- | ----- | -------------------------------------------------------------- |
| Code task (`mode: code`), base slot          | yes   | the size's `agent` Agent                                       |
| Code task, overflow slot                     | yes   | the size's `agent-overflow`, else its `agent` Agent            |
| Owner workspace (`POST /workspaces`)         | yes   | the size's `agent` Agent                                       |
| Project supervisor, coordination child, main | no    | its role's Agent, as today (they read and delegate, not build) |

For `standard` the table is today's behavior: the profile's `agent` Agent, and its
`agent-overflow` Agent on an overflow slot.

## How it flows into CreateSession

1. A new attempt for a code task (create, retry, reassign, handoff successor) or a new owner
   workspace resolves the project's size **once**, in the same step that resolves its Agent
   (and its [Harness](harness.md#pinning)), before kagent is called.
2. The resolved size name and Agent are recorded: the Agent on the attempt (`agent_ref`, as today)
   and the size name on the attempt and the workspace (`workspace_size`).
3. CreateSession is sent unchanged except for `agent`, which is the sized Agent. Uncertain-create
   recovery and replacement reuse the recorded Agent
   ([workspaces](workspaces.md#workspace-harness-resolution)).
4. A size whose Agent kagent does not know, or reports not ready, fails the create the way a missing
   Agent does today. Mainloop does not fall back to a smaller size.

Admission is unchanged: a large workspace takes one slot like any other. When the worker pool has no
room for a bigger VM, kagent's send is not accepted and the task waits for runtime capacity as
[tasks](tasks.md#capacity) describes.

## Running workspaces

A size is pinned for the life of an attempt, like its Harness. Changing a project's size changes
only workspaces created afterwards. A running or sleeping workspace keeps its VM, and a follow-up
reopen of a task keeps its attempt and so its size. To move a running task to the new size, the owner
or its supervisor retries it: the successor attempt resolves the new size and gets a fresh workspace
from the task branch, so only committed and pushed work carries over. Mainloop never resizes, restarts
or replaces a workspace on its own because a size changed.

## Owner surface

- **REST.** `GET /projects/{project_id}/workspace-size` returns `{workspace_size, default_size,
effective_size, sizes: [{name, label}]}`. `PUT` takes `{workspace_size}` (a declared name, or null
  for the default) and returns the same view. An unknown name is `422` with code
  `unknown_workspace_size` and the declared names. Setting the current value records nothing.
  `Project` carries `workspace_size`.
- **MCP.** `project_settings` (main only, as for `max_workers`) gains `workspace_size` and
  `reset_workspace_size`, and its read lists the declared sizes. No supervisor or worker can change
  a size.
- **Audit.** Every change is a row in `project_workspace_size_audit` (who: `owner` or `main` with
  its session id, old and new value), never rewritten.
- **Onboarding.** `project_propose` validates `workspace_size` against the declared names when it is
  called (an unknown name is `[validation]` and nothing is stored), and approving applies it as a
  step after the workspace service. A proposal made before this ships, with a name that is no longer
  valid, applies everything else and records the size as skipped.
- **Web.** The project's settings page shows a size picker with the labels and the effective size.
- **Reads.** The workspace and task views show the size the attempt was created with.

## Not in scope

- Per-task sizes requested by a supervisor, and sizes chosen from a measured build.
- Size-aware admission (a large workspace counting as more than one slot).
- Resizing a live VM.
