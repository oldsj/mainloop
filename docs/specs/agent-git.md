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
  or their guard change. A restart mints at once. The write overwrites one key of the existing
  Secret and keeps its other keys, labels and annotations; it is idempotent, so it has no intent row.
- The token covers the owner's projects of one GitHub owner (one installation): the owner with the
  most projects. Projects of other GitHub owners are not covered, and the sweep logs them.
- Permissions: `contents: write` and `workflows: write` while every covered project's default branch
  is guarded, otherwise `contents: read`. One token has one set of permissions, so a single
  unguarded project makes Git read-only for all of them until it is guarded or removed.

### RBAC

The chart's Role `mainloop-git-token-<release namespace>` in `gitToken.namespace` grants
`get`, `update` and `patch` on that one Secret by `resourceNames`, bound to the release's
`mainloop-backend` ServiceAccount. Kubernetes cannot limit `create` to a name, so Mainloop cannot
create the Secret: the infrastructure repository creates it next to the EgressPolicy. A missing
Secret fails the sweep with `the agent Git token Secret does not exist`, retried every minute.
`gitToken.enabled: false` (the Kind values) renders no Role.

## The default-branch guard

Agents can push any branch the token allows, so the default branch's ruleset is the only thing that
keeps an agent's push off it.

- The project metadata refresh (on import and every 15 minutes) reads the active ruleset rules on
  the default branch through the GitHub App, the same read the merge checks use. The branch is
  **guarded** when the rules include `pull_request` and `required_status_checks` with at least one
  check. A plan without rulesets counts as unguarded. Classic branch protection does not count.
- `projects.default_branch_guarded` records the answer: unknown (never read) until the first read.
  A failed read keeps the last answer and is logged; it never fails the metadata refresh.
- An unguarded project gets one `owner_decision` attention item, `ruleset:<project id>`: "Add a
  ruleset to `<branch>` that requires a pull request and status checks. Until then agents have
  read-only Git." It links to the project, resolves once the branch is guarded or the project is
  gone, and reopens unread if the guard is lost again.
- While any covered project is unguarded or unknown, the token is read-only (above).
- **Exemption.** `gitToken.rulesetExempt` (`GIT_RULESET_EXEMPT_REPOS`, comma-separated
  `owner/name`) lists repositories whose default branch needs no ruleset, for a GitHub plan that
  has none (a private repository on the free plan returns 403 for rulesets). An exempt project
  counts as guarded without a read: it gets no attention item, does not make the token read-only,
  and its brief lets the agent push straight to the default branch. It is an explicit per-repository
  list, not a bypass: every other project still needs a ruleset. Production exempts
  `oldsj/infrastructure` (owner decision, 2026-12-05).
- The GitHub App must not be a bypass actor on the ruleset, or the guard does not hold.

## The brief

A code task's brief carries a `## Repository` section: clone `<html_url>.git` into
`/data/workspace` on the first turn unless it is already checked out there; check out the task
branch, fetching it if it exists on GitHub (a retried task) or creating it from the task's checkout
ref (the project's default branch when none is set); push only that branch; configure no
credentials or remotes; and report a permission refusal as a blocker, since it means the project's
Git is read-only. For an exempt project it instead says the agent may push straight to the default
branch when the task asks for it, and otherwise pushes its branch.

## What CreateSession carries

Only the MCP credential reference. No Git read or push reference and no per-Session Git Secret
(`mainloop-git-read-*`, `mainloop-git-push-*`). Migration 01300 drops the push gate's and the read
transport's tables, the workspaces' frozen reference columns and any Git credential rows; the
Secrets those rows named are left in `kagent` and are deleted by label:
`kubectl -n kagent delete secret -l 'mainloop.dev/purpose in (git-read,git-push)'`.

## Gaps

- One token, one permission set: per-project read-only is not possible with a single injected
  Secret.
