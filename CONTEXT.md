# Glossary

Short definitions of terms Mainloop's docs and code use. The direction behind them is in
[ROADMAP.md](ROADMAP.md#thesis).

## Workspace

One kagent Session of a project's profile Agent. The agent clones the project's repository in it
and works on its own branch. kagent sandboxes it and puts it to sleep when idle. "Workspace" is the
word the owner sees; kagent's own terms (Session, Actor) are the implementation.

## Provider profile

A named entry in Mainloop's registry of native agents: one provider (Claude Code or Codex), the
kagent Agent to use for each role (main, supervisor, child, owner workspace), and the models and
effort levels it offers. Callers pick a profile ID, never a kagent Agent or a credential; model and
effort are chosen per turn on top of it. See [provider profiles](docs/specs/providers.md).

## Harness

The kagent resource that says how an agent runs: runtime, image, CPU and memory, idle timeout and
snapshots. A project's dev environment is a Harness whose image is built `FROM` the upstream
harness image and declared in the infrastructure repository. A project picks one from the
operator's `WORKSPACE_HARNESSES` list; null means the provider profile's own workspace Agent. See
[project Harness](docs/specs/harness.md).

## Safety baseline

The safety bar, equal to a laptop running Claude: a sandboxed Actor per workspace, secrets injected
at the gateway, a ruleset on each default branch where the plan allows one, and approval cards for tools marked
`requireApproval`. Mainloop adds no enforcement layers beyond it. See
[ROADMAP.md](ROADMAP.md#safety-baseline).

## Approval card

The owner's yes or no on one tool call. A tool bound with `requireApproval` pauses in kagent as a
human-in-the-loop request; Mainloop shows it in the inbox and pushes it to the phone, and the
owner's answer goes back to kagent. "Card" means an approval request, not a work item.

## Merge policy

A per-project setting for how an agent's pull request merges: `auto` (the default) merges once
every required check is green on the exact head commit; `approval` asks the owner with an approval
card first. The branch ruleset, where the repository has one, still applies either way. See
[ROADMAP.md](ROADMAP.md#decisions) and [merge policy](docs/specs/merge-policy.md).
