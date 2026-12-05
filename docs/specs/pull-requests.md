# Pull request creation

See also [GitHub issue, pull request and Dependabot alert reads](github-reads.md) for the read-only
`get_issue`, `get_pull_request` and `list_dependabot_alerts` tools, and [CI checks](ci.md) for `check_status` and `watch_checks`; both reuse the same
GitHub App credential described below.

The `open_pull_request` Mainloop MCP tool is available to authenticated `main` and `child`
bindings and to new owner workspaces enrolled through `POST /workspaces`. Unknown roles,
standalone sessions and retained legacy workspaces cannot discover or invoke it. A checkout or
tool discovery does not enroll a binding.

## Go server (migration slice G10)

This section describes the Go server in `server/internal/{prs,merge}`.

History before `e776537` describes the retired Python backend. Where other text on this page differs from the Go status, the Go status is current.

### PR creation is a durable intent

Every `open_pull_request` call writes a row first and a reconcile loop carries it out; no database
transaction or lock is held across a GitHub request. A tool call writes the row, wakes the loop, and
polls the row for up to `Settle` (20 s by default) before it returns the state it has. The MCP
process runs no loops, so a call that is cut off or repeated never sends a second PR: the row is the
authority and the loop is the only sender. The merge tools are synchronous instead (see
[Merge tools](#merge-tools)).

The loop logs each creation that ends refused, uncertain or created (creation id and reason or PR
number, never GitHub free text), and the MCP process logs each refused tool call with the tool name
and the session binding; the log line carries the refusal text, which can include branch names. `Settle` is set by the service constructors the processes use; a bare
`Service` with a zero `Settle` returns at once.

### `open_pull_request`

States of a `pr_creations` row: `pending` (written; nothing sent) → `dispatching` (the claimer
checked the branch and found no PR, and is about to POST) → `created` or `refused`, with
`uncertain` for a POST whose outcome is unknown. `created` and `refused` are final.

- The row is keyed `pr:<owner>:<request id>`; the same id with other arguments is a conflict. One
  intent may be in flight per owner, repository and head/base at a time; a second request for
  the same head finds the first.
- Before the one POST the loop lists the PRs for the head (open and closed); one match is adopted
  (`created`) and no PR is created in that case. Otherwise, immediately before it marks the row
  `dispatching`, it re-reads the repository identity, the default branch (the recorded base) and the
  head branch tip. A definite mismatch is refused with no POST: `repository_mismatch`,
  `default_branch_moved`, `branch_moved` (the tip is not `expected_sha`) or `branch_missing`. A read
  that fails is retried; nothing was sent. The POST names only the branch, and GitHub offers no
  expected-head guard on it, so a branch that moves between this read and the POST can still open a
  PR on a newer head. That window is the length of one request; the merge tools check the head
  against `expected_sha`, so such a PR is refused as `stale_head` unless the agent names the new head. After the POST may have run, the
  loop only looks.
- A POST whose outcome is not known (transport failure, 5xx, a body that is not the PR asked for)
  leaves the row `uncertain`. An uncertain row is only ever re-checked by listing the head; it is
  never POSTed again, even when the list is empty, because absence does not prove the earlier
  request failed. If no PR appears within `Window` (10 min), the row is `refused` as
  `not_created` and the caller needs a new request id.
- A 4xx on the POST (other than 429) is a definite refusal recorded as `github_<status>`; GitHub's
  free text is never stored. A 429 returns the row to `pending` and is retried later.

## Inputs and authority

Inputs are `project_id`, `branch`, `expected_sha` (40 lowercase hexadecimal characters),
`title`, `body`, and a stable `request_id`. The request cannot select a repository URL,
remote, base branch, API host, or token. Branch inputs must be feature branch names, not
revision expressions or fork-qualified heads.

Mainloop resolves the active binding and owner-owned project from PostgreSQL. A child needs its
session's project, repository, and workspace repository to match the project, and its requested
branch to match the workspace branch. A workspace grant additionally requires the exact
project ID, canonical session/workspace repositories, matching session and workspace branches,
a valid feature branch and a live kagent runtime. Missing or inconsistent rows deny the call.
Revoked, archived, finished, deleted or runtime-deleted bindings cannot create PRs. The server
verifies the repository identity and remote branch SHA against GitHub. The head must be in the
project's repository and cannot be its current default branch. The base comes from GitHub's
current default branch, rather than cached project metadata. Identity and authority are
refreshed before creation.

`whoami` reports non-secret grant status and, for an enrolled workspace, its server-resolved
project ID, workspace/session ID, canonical repository and stored branch. It returns
`scope_unavailable` if the grant exists but its scope rows do not agree. An ungranted binding
cannot authenticate to call `whoami`.

Mainloop authenticates as a private GitHub App installed on selected repositories.
The backend requires `GITHUB_APP_ID` (the positive numeric App ID) and
`GITHUB_APP_PRIVATE_KEY` (single-line standard base64 of the complete unencrypted RSA PEM,
at least 2048 bits). Leading and trailing ASCII whitespace is stripped from both
values; interior whitespace, including wrapped base64, is rejected. The key is
decoded and validated at first GitHub use; invalid
configuration errors never include its input. There is no installation ID setting,
PAT fallback, or unauthenticated fallback. A repository without an installation is
refused with `GitHub App not installed on <owner/repo>`.

An RS256 App JWT uses the App ID as issuer, an issued-at time 60 seconds in the past,
and expiry nine minutes in the future. Mainloop discovers the installation with
`GET /repos/{owner}/{repo}/installation`, then requests an installation token with
`repositories: [name]` and only the permissions required by the endpoint. Tokens are
cached in process per installation, canonical repository, and sorted permission set
until 60 seconds before expiry. Concurrent callers for the same repository share
one mint. Refresh rechecks the repository installation. Each client is bound to one
repository and refuses cross-repository use before HTTP. JWTs, keys, tokens and raw
upstream failures are never logged or returned.

Configure the App with Checks read, Commit statuses read, Contents read/write,
Pull requests read/write, Issues read/write, Dependabot alerts read, Administration read,
Workflows read/write, and Metadata read (see [production deployment](../production-rollout.md#github-app-permissions)).
Tokens request Metadata read for repository lookup and branch rules, Contents read for branches
and commits, Administration read for classic protection, Checks read
for runs/suites, Commit statuses read for status contexts, Pull requests read for PRs,
files, reviews and comments, Pull requests write with Contents read for PR creation (GitHub checks
the head branch with the same token and answers a private repository with 422 `head invalid`, not
403, when Contents is missing), Pull requests write for review-comment reactions,
Contents write for squash merge, Issues read for issues, labels and issue comments, Issues write to
file an issue or comment ([issue writes](issue-writes.md)), and Dependabot alerts read for
`list_dependabot_alerts`. Current API callers do not need Workflows write;
that registration permission is not included in their tokens.

PR/project monitoring uses the same repository-scoped transport and App auth.
The separate default-off Git publication transport has its own
credential contract in [Git authority](push-gate.md).

Requests go only to `https://api.github.com`,
with bounded timeouts, response sizes, and pagination; redirects and environment proxies
are disabled. Each API call has a 15 second total deadline, a 10 second network timeout,
a 2 MB response limit, and PR listing stops at 10 pages of 100 results. Hitting a limit
fails closed. Creation POST refusals expose only the bounded validation fields described
below; other upstream bodies, transport errors, and credentials are never returned to
the agent. Returned PR links are constructed from verified repository identity and number.
Compressed wire bodies are decoded once; the size limit applies to decoded bytes and
reconstructed responses omit wire encoding/framing headers. Installation-token mint failures,
including 404, remain opaque authentication failures. Only a genuine 404 from the classic
protection read supports treating classic protection as absent.
The REST endpoints are described in [GitHub's pull request API](https://docs.github.com/en/rest/pulls/pulls).

## Deduplication, refusals and uncertain results

A PostgreSQL ledger records request IDs and normalized payload hashes per owner, and
serializes creation for each owner/repository ID/head/base tuple. Reusing an ID with another
payload conflicts. Another request ID for the same tuple and payload shares its creation;
a changed payload conflicts while that intent is uncertain or created. A definite refusal
releases the tuple so a new request ID can create a new intent with the same or corrected
payload. Old request IDs remain bound to their original terminal refusal. A created tuple
still requires a new feature branch for a different candidate.

Before creating, Mainloop lists matching PRs, including closed PRs, and verifies their
repository IDs, branches, and head SHA. A single matching PR returns `state: created`,
`pr_number`, `url`, `head_sha`, and `base`. Several matches leave the result uncertain;
a mismatching head, base, or fork repository is refused.

Only the caller that first persists an intent may send its single creation POST. No database
transaction spans a GitHub request. After a timeout, crash, or unusable creation response,
retry the same request ID to reconcile by listing the persisted tuple. Mainloop does not
send another creation POST, even if the list is empty: absence cannot prove that an earlier
creation will never appear. A crash before the first POST can likewise leave an intent
uncertain. Uncertain results return `state: uncertain` and the request ID; they do not claim
success or failure. Already recorded results are returned without another creation.

A creation POST returning HTTP 4xx, excluding 408 and 429, is a definite refusal and
records `state: refused`, integer `http_status` and `github_errors`. Diagnostics use
fixed allowlists; upstream free text is never echoed or truncated into a result or log.
`github_message` is included only for the exact messages `Validation Failed`, `Not Found`,
`Resource not accessible by integration`, `Must have admin rights to Repository.`, and
`Bad credentials`; other messages are omitted. Errors retain at most ten entries, with
only `resource`, `field` and `code`. Unknown or malformed values become `null`.
Resources are `PullRequest` or `Repository`. Fields are `head`, `base`, `title`, `body`,
`issue`, `draft`, `head_repo`, `maintainer_can_modify`, `head.ref`, `head.sha`, `base.ref`,
or `base.sha`. Resources and codes must also match `[A-Za-z][A-Za-z0-9_]{0,39}`;
fields must match `[A-Za-z][A-Za-z0-9_.]{0,63}`. A name grammar alone can admit encoded
credentials, so names must belong to the fixed vocabulary as well.
Codes are limited to GitHub's [documented validation codes](https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api#validation-failed):
`missing`, `missing_field`, `invalid`, `already_exists`, `unprocessable`, or `custom`.
Free-text `errors[].message` is never returned. Recognized messages may instead produce
`github_hints` containing only `no_commits`, `already_exists`, or `draft_unsupported`;
an invalid `head` field produces `invalid_head`. Hints are deduplicated and bounded to
these four values. Server logs include only the status and the same allowlisted diagnostics.
No headers, arbitrary error fields or full bodies are exposed. Malformed, oversized or incomplete error bodies
still yield a definite refusal once the HTTP status is observed, with generic diagnostics
if necessary. Reusing that request ID returns its recorded refusal without GitHub calls.
Correct the reported cause and use a new request ID to try again; each new intent still
lists matching PRs and refreshes authority and the branch before its sole POST.

Transport failures before a definite status, timeouts, HTTP 408/429, HTTP 5xx, redirects
and invalid 2xx bodies remain uncertain. Installation discovery or token-mint refusals
never count as creation POST refusals.

Creation and refusal settlement share the tuple lock and return the authoritative stored
row. If another caller has already settled the intent, its recorded result wins. A stale
matching PR listing cannot replace a recorded refusal or attach that PR to the task;
the caller returns the same refusal as subsequent request-ID replays.

GitHub does not provide a head-SHA precondition for PR creation. Mainloop validates the head
immediately before POST and verifies the response; if the branch changes during creation,
the outcome stays uncertain. Default-branch movement before dispatch refuses creation; no
implicit retargeting occurs.

## Scope and evidence

This tool creates PRs only. It does not merge, edit merge policy, create inbox items, approve
changes, or grant agents GitHub API access. Existing native-session delivery behavior is
unchanged. The default tests use scratch PostgreSQL and a fake GitHub HTTP transport;
they are not live GitHub or deployment proof.

Project merge policy and the HITL storage contract are described in
[Merge policy](merge-policy.md). The merge tools are described below.

Workspace branch mismatches report "branch does not match this workspace"; a mismatch
with the stored project default branch reports "default branch is not allowed".
These reasons are returned only after verifying the owned project and workspace scope;
missing or unauthorized bindings retain the generic ownership refusal. Live GitHub default
branch checks still reject a default PR head.

## Merge tools

`MAINLOOP_MERGE_TOOLS_ENABLED=true` is an explicit operator enablement gate. Without
that exact value, merge tools are absent from discovery and invocation is refused.
Production manifests keep it false. Ordinary tools remain at `/mcp`; the separate
`/mcp/merge-approval` surface lists and accepts only `merge_pull_request_with_approval`.
Server filtering applies even when a harness ignores binding tool selection.

The tools are thin and synchronous: each call reads GitHub, decides and returns. There are no
proposals, request ids, merge ledger or background merge loop. The project's
[merge policy](merge-policy.md) (`auto` or `approval`) is read on each call.

- `merge_pull_request(project_id | repository, pr_number, expected_sha)`:
  1. Refuses with `approval_required` when the project's policy is `approval`.
  2. Reads the PR. An already merged PR returns status `merged` with its `merge_sha`. A closed
     PR is refused `not_open`, a draft `draft`, and a head that moved from `expected_sha`
     `stale_head`.
  3. Reads the CI checks of that exact head SHA with the [CI](ci.md) package's per-SHA reading,
     the same judgment `check_status` gives, and refuses `checks_failed`, `checks_pending` or
     `no_checks` unless they are green.
  4. Squash-merges with GitHub's `sha` guard set to that exact head, so a head that moves in
     between is refused by GitHub. When the merge call's outcome is uncertain, it re-reads the PR
     rather than sending the merge again.
- `merge_pull_request_with_approval` takes the same arguments and makes the same exact-head
  green check. It is served only on `/mcp/merge-approval`, which kagent binds with
  `requireApproval`, so kagent shows the owner an ordinary tool-approval card before the call
  reaches Mainloop. Mainloop relies on that card and checks no recorded decision of its own. It
  works under either policy; under `approval` it is the only way to merge.
- `get_pull_request_merge_status(project_id | repository, pr_number)` is read-only: the policy,
  PR state, head SHA, the CI verdict on that head, and the merge SHA when merged.

Main, child and enrolled owner-workspace bindings are supported, with the same live
project/workspace authority as PR creation. A session other than the main thread names its own
`project_id` and must give `expected_sha`. The main thread works across all of the owner's
imported projects: it names the project by `project_id` or by `repository` (`owner/name`,
case-insensitive, exactly one of the two), and may omit `expected_sha` to take the current head.
Merge tools are listed only for actors that hold `open_pull_request`. Standalone observed
sessions and legacy workspaces gain no MCP credential or merge permission. Enrolling a
workspace does not enable merge tools or production flags.

A merge answer carries no check names or upstream text; `check_status` is the diagnostic read
(see [CI checks](ci.md#why-check_status-returns-check-detail-and-merge_pull_request-does-not)).
The default tests use a fake GitHub HTTP transport; they are not live GitHub proof.

## Durable coding-task publication (source implementation; qualification pending)

For a delegated coding task, publication is bound to its current attempt, native binding,
workspace and writer generation. The PR creation intent remains in `pr_creations`; its ID
is referenced from that attempt's existing evidence references before dispatch. A verified
result updates `TaskProjection` through the existing atomic projection/event helper.
An existing intent without that exact attempt association is refused, including a successor
trying to adopt an uncertain source intent. No task publication table is introduced.

Merges are not tied to an attempt: an agent's merge tool reads current policy and exact-head CI
at call time (see [Merge tools](#merge-tools)). Task summaries and reports supply no publication.

CI evidence records the exact head, collection timestamp, completeness and pending/failure
state. Missing checks, unreadable evidence, a mismatched head, a future timestamp or evidence
older than five minutes are unknown.

A code task waiting on publication completes once its own pull request is observed merged at
the head it published, whoever merged it (an agent's merge tool, the owner on GitHub or anyone
else). It does not complete the parent coding task; runtime fencing and cleanup remain a separate
lifecycle operation. Closed without merge is a separate observed PR state.

The read-only projection refresh port performs bounded GitHub reads and never sends native
turns or merges. Its installation and stale-CI read masking are reserved for serialized shared
service integration. The initial PR-intent claim and attempt association currently use two
transactions: a crash between them leaves an unassociated uncertain intent that fails closed.
Atomic claim/association and handoff holds for uncertain PR intents require the shared
integration contracts before production qualification. Prepared offline/PostgreSQL tests are
not executed or live proof. Existing production enablement flags remain unchanged.
