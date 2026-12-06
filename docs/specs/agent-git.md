# Agent Git

Status: implemented in `server/` (2026-12-05), not yet proven live. The live proof needs the
infrastructure repository's EgressPolicy `github` and token Secret. Replaces the
[Git read transport](git-transport.md) and the [push gate](push-gate.md), both removed. See the
[re-scope decisions](../../ROADMAP.md#decisions) and the [safety baseline](../../ROADMAP.md#safety-baseline).

Agents clone, branch and push straight to GitHub. Mainloop serves and proxies no Git: nothing in
Mainloop answers `info/refs`, `git-upload-pack` or `git-receive-pack`. GitHub's own ref
advertisement reaches the agent, so pushes send only the objects GitHub lacks.

## The token

- `serve-api` mints one GitHub App installation token and writes it into one Secret, by default
  `kagent/mainloop-github-app-token`, under two keys in one update:
  - `token`: the raw token. The gateway sends it to `https://api.github.com` as
    `Authorization: Bearer <token>`.
  - `git-basic`: `base64("x-access-token:<token>")`. The gateway sends it to `https://github.com`
    as `Authorization: Basic <git-basic>`, the only form GitHub accepts for an App token over Git
    smart HTTP. The EgressPolicy can add a prefix but cannot encode, so Mainloop writes it encoded.

  The chart's `gitToken.secretName`, `gitToken.namespace`, `gitToken.key` and `gitToken.basicKey`
  set them (`GIT_TOKEN_SECRET_NAME`, `GIT_TOKEN_NAMESPACE`, `GIT_TOKEN_KEY`,
  `GIT_TOKEN_BASIC_KEY`); mainloop-dev uses `mainloop-dev-github-token`.

- infra's upstream EgressPolicy `github` injects those keys on `https://github.com` and
  `api.github.com`. The gateway replaces a placeholder header the request already carries, so the
  Harness sets Git's `http.https://github.com/.extraHeader` to a placeholder `Authorization`.
  Agents configure no credentials; they never see the token. The gateway caches a Secret's value
  for up to five minutes, which the ten-minute expiry margin below covers.
- The refresh is a sweep (`agent-git-token`, every minute). It mints a new token every 30 minutes,
  ten minutes before GitHub's expiry if that comes first, and at once when the projects it covers
  change. A restart mints at once. The write overwrites one key of the existing
  Secret and keeps its other keys, labels and annotations; it is idempotent, so it has no intent row.
- The token covers the owner's projects of one GitHub owner (one installation): the owner with the
  most projects. Projects of other GitHub owners are not covered, and the sweep logs them.
- Permissions: `contents: write` and `workflows: write` on every covered project, always. One
  Secret is injected for the whole `https://github.com` origin (the EgressPolicy matches origins,
  not paths), and one installation token carries one set of permissions for all the repositories
  it covers, so access cannot differ by project. Each refresh logs `agent git token refreshed`
  with `write: true` (owner decision, 2026-12-05).

### RBAC

The chart's Role `mainloop-git-token-<release namespace>` in `gitToken.namespace` grants
`get`, `update` and `patch` on that one Secret by `resourceNames`, bound to the release's
`mainloop-backend` ServiceAccount. Kubernetes cannot limit `create` to a name, so Mainloop cannot
create the Secret: the infrastructure repository creates it next to the EgressPolicy. A missing
Secret fails the sweep with `the agent Git token Secret does not exist`, retried every minute.
`gitToken.enabled: false` (the Kind values) renders no Role.

## The default branch

Mainloop does not read or require a ruleset. Where a repository has a ruleset on its default branch,
GitHub enforces it and refuses an agent's direct push; a repository without one (a private
repository on the free plan, where rulesets are unavailable, or a public one with none set) takes
whatever the token allows. The brief tells every agent to work on its branch and land through a
pull request. The GitHub App must not be a bypass actor on a ruleset, or the ruleset does not hold
for agents.

## The brief

A code task's brief carries a `## Repository` section: clone `<html_url>.git` into
`/data/workspace` on the first turn unless it is already checked out there; check out the task
branch, fetching it if it exists on GitHub (a retried task) or creating it from the task's checkout
ref (the project's default branch when none is set); work on that branch and open a pull request,
never pushing to the default branch; configure no credentials or remotes; and report a push refused
for permission as a blocker.

## What CreateSession carries

No credential reference: MCP uses the kagent Actor JWT, and Git the gateway-injected token. No Git
read or push reference and no per-Session Git Secret (`mainloop-git-read-*`, `mainloop-git-push-*`).
Migration 01330 drops the push gate's and the read transport's tables and the workspaces' frozen
reference columns; 01370 drops the `credentials` table ([credentials](credentials.md#per-session-credentials-removed)).

## Gaps

- One token, one permission set: per-project read-only is not possible with a single injected
  Secret, so a repository without a ruleset relies on the brief alone to keep agents off its
  default branch.
- Migration 01360 drops `projects.default_branch_guarded` and the `git_ruleset` attention items
  that the earlier ruleset gate wrote.
