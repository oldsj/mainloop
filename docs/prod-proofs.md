# Production proofs

Superseded (2026-12-05): rows that prove [privileged actions](specs/privileged-actions.md) (`command.exec` and the executor) will not be run; ops writes become `requireApproval` tools on the ops-tools MCP server. See [re-scope decisions](../ROADMAP.md#decisions).

Status: **procedures written; none run yet.** This page gives the procedure for each capability that
is built but not yet proven on production. Each procedure lists the expected evidence, the pass/fail
rule, the cleanup, and how its row changes once it passes. A spec says "proven on prod on <date>"
only after its procedure here has passed (the labels are defined in
[agents and permissions](architecture/agents-and-permissions.md)).

The rows come from the owner's parity list, which compares what they do locally with what Mainloop
does on production. The list itself is kept outside this repository; the row numbers below are its
row numbers.

| Row | Capability                           | Built                                                                                    | On prod    | Procedure                               |
| --- | ------------------------------------ | ---------------------------------------------------------------------------------------- | ---------- | --------------------------------------- |
| 3   | A new repository, ad hoc             | No repo-create tool; `command.exec` with a run secret can run `gh repo create`           | not proven | [Row 3](#row-3-a-new-repository-ad-hoc) |
| 13  | Any other command (the escape hatch) | `command.exec` ([privileged actions](specs/privileged-actions.md))                       | not proven | [Row 13](#row-13-the-escape-hatch)      |
| 14  | Watches and timers                   | Loops proven; [scheduled runs](specs/scheduled-runs.md) built                            | loops only | [Row 14](#row-14-scheduled-runs)        |
| 16  | iPhone app, end to end               | [iOS app](specs/ios-app.md) on TestFlight; first pairing fixed in #589                   | not proven | [Row 16](#row-16-the-iphone-app)        |
| 23  | Network diagnostics from the LAN     | `command.ssh` to an allowlisted host; the ops agent's fixed-port check (deployment repo) | not proven | [Row 23](#row-23-network-diagnostics)   |
| 24  | `psql` to an in-cluster database     | `command.exec` with cluster reach; the data-namespace guard (#582)                       | not proven | [Row 24](#row-24-psql-in-the-cluster)   |

## Rules for every proof

- **Who runs it.** Each proof is a task titled `[proof] <row>: <capability>` in the mainloop
  project, delegated by a supervisor, never a standalone root task. A child task cannot call
  `request_privileged_action` or the `schedule_*` tools: only main (depth 0) and a coordinating
  supervisor (depth 1) on an Agent in `MAINLOOP_LOCKED_AUTO_AGENTS` can request `command.exec`,
  `command.ssh` and the other privileged types; only main has the `schedule_*` tools. So the
  `[proof]` task prepares the exact request, its **issuer** (the supervisor, or main where noted)
  sends it and passes the returned ids and results back with `follow_up`, and the `[proof]` task
  checks them against this page and reports. The issuer reads results with `get_privileged_action`;
  only the requesting session can.
- **Approvals.** The owner decides every approval card. A proof that waits on a card waits on the
  owner; nobody else answers it, and a card that expires counts as a denial, not a failure of the
  proof.
- **Scope.** A proof changes production only as far as its procedure says, and its cleanup undoes
  that. Scripts are read-only unless the step says otherwise.
- **Record the build.** At the start, note the production revision (`GET /health` → `revision`,
  the sha7 of `main`). A proof proves that revision. A docs-only merge does not roll production
  ([production rollout](production-rollout.md)), so merging this page changes nothing deployed.
- **Evidence.** Ids, outputs and screenshots, never claims. Outputs are copied from the tool
  result (they are already redacted). Sanitize host addresses, the GitHub token's item name and
  anything private before the evidence goes into a pull request.
- **A preflight refusal is a finding, not a failure.** `[unavailable]` or `preflight_failed`
  (the toolbox, cluster reach or ssh not enabled in the deployment's values) means the deployment
  is not ready. The proof reports `blocked` naming the setting; the fix is in the deployment
  repository, through GitOps.
- **On pass**, the `[proof]` task opens one docs pull request that:
  1. moves the row in the table above to `proven on prod <YYYY-MM-DD>, <revision>`, with a link to
     the proof task;
  2. updates the status line of the spec named in the row's procedure the same way;
  3. adds a short entry under [Results](#results): date, revision, proof task link, the evidence
     ids.

  The dispatcher then marks the owner's parity list row 🟢 with the same date and link.

- **On fail**, nothing in this page changes except a Results entry with the failing step and its
  output. The dispatcher plans the fix.

## Row 13: the escape hatch

Proves `command.exec` end to end on prod: a denied request runs nothing, a re-run after a denial
opens a fresh card instead of replaying the denial, and an approved run's output reads back.
Spec: [privileged actions](specs/privileged-actions.md), `command.exec`. Issuer: the supervisor.
Waits on the owner for two cards.

The script used by every step (`reach: internet`, `timeout_seconds: 60`):

```bash
echo "mainloop-proof-13 $(date -u +%Y-%m-%dT%H:%M:%SZ)"
uname -m
curl -sS -o /dev/null -w 'example.com %{http_code}\n' https://example.com
```

1. **Deny.** The issuer sends `request_privileged_action` with `request_id: proof-13-deny`,
   `type: command.exec`, `args: {target: toolbox, script: <above>, reach: internet}` and a
   `reason` that asks the owner to **deny** it. The owner presses Deny.
2. **Readback of the denial.** `get_privileged_action` on that id shows state `denied`, a
   `decided` event and no `command_started` or `executed` event. Sending step 1 again with the same
   `request_id` returns the same action with `replayed: true`, and no new card appears.
3. **Re-run.** The issuer sends the same type and args with `request_id: proof-13-rerun`. A new
   action id comes back and a new card appears. The owner presses Approve.
4. **Readback of the run.** The completion message arrives (its id is the action id). Then
   `get_privileged_action` shows state `succeeded`, exit code 0, output containing
   `mainloop-proof-13`, an architecture line and `example.com 200`, the frozen image digest and
   reach `internet`, `approval_channel`, and the events `decided`, `command_started`
   (`toolbox <short digest>`) and `executed`.
5. **Owner's audit.** Both actions show on the owner's `/privileged` page, the denied one with no
   run.

**Evidence:** both action ids; the replay result (`replayed: true`); the readback of the run
(state, exit code, output, events); a screenshot of `/privileged` listing both.

**Pass:** steps 1 to 5 hold. **Fail:** the denied action ran (any `command_started` event), the
re-run returned the denied action, the approved action is not `succeeded`, or its output differs.
An `uncertain` run is a failure to investigate; it is never retried.

**Cleanup:** none in Mainloop: the actions are audit records and stay. The executor deletes the pod
and its Secret once the action is final; the issuer confirms there is no undecided action left
(`cancel_privileged_action` on any that is).

## Row 14: scheduled runs

Proves a schedule fires on prod and that a run past its timeout is recorded as timed out and
raises an inbox item. Spec: [scheduled runs](specs/scheduled-runs.md). Issuer: **main** (only main
has the schedule tools; the owner can do the same from `/schedules` instead). No approval card.

Pick a fire time `M H D Mo` five minutes ahead in UTC, and a second one `M2 H2 D2 Mo2` five minutes
after that. A full date makes each schedule fire once.

1. **A normal run.** `schedule_create` with `request_id: proof-14-run`, `name: [proof] 14 run`,
   `schedule: "M H D Mo *"`, `time_zone: UTC`, `execution_timeout_seconds: 900` and the prompt
   `This is a scheduled-run proof. Reply with exactly "mainloop-proof-14 ran" and nothing else. Do
not use any tool.`
2. **A timed-out run.** `schedule_create` with `request_id: proof-14-timeout`,
   `name: [proof] 14 timeout`, `schedule: "M2 H2 D2 Mo2 *"`, `time_zone: UTC`,
   `execution_timeout_seconds: 5` and the same prompt. The timeout includes queueing and
   provisioning, so five seconds cannot be met.
3. `schedule_list` shows both, with the agreed next run times.
4. After each fire time, read the schedule's Executions on `/schedules/<id>` (main has no tool for
   executions; the owner or a browser screenshot reads them):
   - `proof-14-run`: one execution, "Scheduled run", state `succeeded`, with "Open session"; the
     session's transcript ends with `mainloop-proof-14 ran`.
   - `proof-14-timeout`: one execution, state `timed_out`; its session ended `failed`; an inbox
     item `sched_exec_<execution id>`, "Scheduled run timed out", priority high, whose context names
     the schedule and execution ids.

**Evidence:** both schedule ids; both execution ids and states; the run's session id and final
reply; the inbox item id; screenshots of both Executions lists and the inbox item.

**Pass:** the first run succeeds with the reply, the second is `timed_out` with its inbox item, and
each fired exactly once. **Fail:** a schedule did not fire within five minutes of its time, fired
twice, or ended in another state.

**Cleanup:** `schedule_delete` both ids, then `schedule_list` no longer shows them. Check that no
session from either is still running (cancel it from the session if one is). Dismiss the inbox
item. Past executions and their sessions stay, as the spec says.

## Row 24: psql in the cluster

Proves a `psql` query against an in-cluster database through a cluster-reach run, and that the
guard (#582) refuses the same reach into Mainloop's own database. External databases are out of
scope. Spec: [privileged actions](specs/privileged-actions.md), `command.exec` cluster reach and
the kubectl proxy's data namespaces. Issuer: the supervisor. Waits on the owner for one card.
Needs row 13 passed and `executor.toolbox.clusterReach` on.

The target is a database the owner names (see [decisions](#decisions)); below it is
`<ns>`, pod `<pg-pod>`, database `<db>`. It must not be `mainloop` or a namespace in
`executor.dataNamespaces`.

A cluster-reach run cannot read Secrets and cannot take run secrets, so it cannot get a database
password. The run therefore uses `kubectl exec` into the Postgres pod and `psql` there over the
local socket, which the guard allows outside the data namespaces. `psql` through
`kubectl port-forward` would need a password the run has no way to read.

Script (`reach: cluster`, `timeout_seconds: 120`), `request_id: proof-24`:

```bash
echo "mainloop-proof-24 allowed:"
kubectl -n <ns> exec <pg-pod> -c postgres -- \
  psql -d <db> -Atc "select 'mainloop-proof-24', current_database(), current_user, version()"
echo "mainloop-proof-24 guarded:"
pod=$(kubectl -n mainloop get pods -l cnpg.io/cluster -o name | head -n 1)
if out=$(kubectl -n mainloop exec "$pod" -c postgres -- true 2>&1); then
  echo "UNEXPECTED: exec into mainloop was allowed"; exit 1
else
  echo "$out"
fi
```

1. The issuer sends it. The card shows the script, reach `cluster` and the `cluster-admin` tag.
   The owner approves.
2. `get_privileged_action` shows state `succeeded` and output with: `mainloop-proof-24` and the
   database's name, user and version after `allowed:`; and after `guarded:`, kubectl's error
   carrying `refused by the executor: prod Mainloop's database namespace`.

**Evidence:** the action id; the readback (state, output, events); the guard's refusal line.

**Pass:** both halves as above. **Fail:** the query did not return, or the exec into `mainloop`
was allowed (`UNEXPECTED`, exit 1): that is a guard failure, and the owner hears of it at once.

**Cleanup:** none: the query reads, the refused exec never reached the pod, and the executor
deletes the run's pod and Secrets.

## Row 23: network diagnostics

Proves `ping`, `dig` and `curl` run from inside the home network. Issuer: the supervisor. Waits on
the owner for one card. Needs `executor.ssh.enabled` and the executor's home-network address with
its router rules (the network change in the
[privileged actions design](design/privileged-actions.md)); without them the request is
`[unavailable]` or `preflight_failed` (`unreachable`), and the proof reports `blocked` on that.

Decision: the toolbox stays off the LAN. A `command.exec` run reaches the internet or the cluster
API, never the home network (`lan:<host>` is not built). The ops agent's fixed-port check answers
"is this port open", which covers routine reachability. For anything else, the diagnostic runs
**on** an allowlisted home-network host through `command.ssh`, with that host's own tools. That
needs no Mainloop change, and each run is one approval card showing the exact command.

The host is one the owner names from `executor.ssh.hosts` and that has `ping`, a resolver tool and
`curl` (see [decisions](#decisions)). The targets are the owner's choice; below,
`<lan-ip>` is another home-network host, `<lan-name>` a local DNS name and `<lan-url>` a local web
service.

`command.ssh` with `request_id: proof-23`, `target: <host>`, `timeout_seconds: 60` and

```sh
sh -s
```

with stdin:

```sh
echo mainloop-proof-23
ping -c 3 <lan-ip>
nslookup <lan-name> || dig +short <lan-name>
curl -sS -o /dev/null -w '%{http_code}\n' <lan-url>
```

1. The issuer sends it; the card shows the host, user, host key and the stdin. The owner approves.
2. `get_privileged_action` shows state `succeeded`, exit code 0, and output with
   `mainloop-proof-23`, three ping replies, the name's address and an HTTP status.

**Evidence:** the action id; the readback, with home-network addresses replaced by placeholders
before it goes into a pull request.

**Pass:** all three tools answered from the LAN host. **Fail:** any tool failed while its target is
known to be up (check from the owner's own machine). A failure caused by the host lacking a tool
means choosing another host, not a code change.

**Cleanup:** none: the commands only read.

## Row 3: a new repository, ad hoc

Proves Mainloop can start work in a repository that did not exist: create it, add it as a project,
run a code task in it to a merged pull request, then remove it. Issuer: the supervisor (repository
and project steps) and the owner (the GitHub App install). Waits on the owner for three approval
cards and possibly one GitHub step. Needs row 13 passed and `executor.toolbox.secrets.enabled`.

Mainloop's GitHub App cannot create repositories (installation tokens cannot create one under a
user account, and the App has Administration read only). The run therefore uses the owner's GitHub
token from 1Password as a run secret, sent only to `api.github.com`.

The repository is `oldsj/mainloop-proof-<YYYYMMDD>`, private. `<item>/<field>` is the 1Password
item in the `kubernetes` vault that holds a token allowed to create and delete repositories (see
[decisions](#decisions)).

1. **Create.** `command.exec` with `request_id: proof-3-create`, `reach: internet`,
   `secrets: [{ref: "op://kubernetes/<item>/<field>", name: gh}]`, `hosts: [api.github.com]`:

   ```bash
   export GH_TOKEN="$(cat /run/secrets/gh)"
   gh repo create oldsj/mainloop-proof-<YYYYMMDD> --private --add-readme \
     --description "Mainloop production proof; delete after"
   gh repo view oldsj/mainloop-proof-<YYYYMMDD> --json nameWithOwner,visibility,defaultBranchRef
   ```

   The owner approves. Readback: `succeeded`, and the repository's name, `PRIVATE` and `main`.

2. **The App.** If the GitHub App is installed on selected repositories only, the owner adds the
   new one in GitHub.
3. **Project.** The supervisor calls `project_propose` with `request_id: proof-3-project` and
   `repository: oldsj/mainloop-proof-<YYYYMMDD>`; it reports the App as `installed`. The owner
   approves the card. Reading it again with the same `request_id` returns the project id.
4. **Work.** The supervisor delegates one code task in the new project, "Add a hello file", which
   commits `hello.txt`, opens a pull request and merges it on green (no CI: merge when mergeable).
5. **Delete.** `command.exec` with `request_id: proof-3-delete` and the same secret and hosts:

   ```bash
   export GH_TOKEN="$(cat /run/secrets/gh)"
   gh repo delete oldsj/mainloop-proof-<YYYYMMDD> --yes
   if gh repo view oldsj/mainloop-proof-<YYYYMMDD> >/dev/null 2>&1; then exit 1; fi
   echo mainloop-proof-3 deleted
   ```

   It is tagged destructive, so its card waits one hour. The owner approves.

**Evidence:** the create and delete action ids and readbacks; the project id; the code task's
link, its pull request and merge commit in the new repository.

**Pass:** steps 1 to 5 succeed. **Fail:** any step fails; record which. If step 1 failed after
the repository was made (an `uncertain` run), check with `gh repo view` in a new run before doing
anything else.

**Cleanup:** the repository is deleted in step 5. The project row stays: Mainloop has no way to
remove a project yet (see [fixes](#fixes)). Until that lands, the owner retires its supervisor
(`POST /projects/<id>/supervisor/retire`) and the row is listed here as left over. The code task's
workspace ends with the task.

## Row 16: the iPhone app

Proves the TestFlight app on the owner's phone end to end against production. Spec:
[iOS app](specs/ios-app.md) and [devices](specs/devices.md). Run by the owner on their phone; the
`[proof]` task writes up the evidence they send. Waits on the TestFlight build with the pairing
fix (#589), which the owner approves in the `testflight` environment, and on the task
"iPhone app: let the web page past the login safely" (8c4d04b4), which adds the gateway route for
the device cookie.

1. **Pair.** Install the build, sign in with Pocket ID; the app shows Paired.
2. **Keep the device.** In a browser, the Needs-you item "New device registered: <name>" appears;
   answer Keep.
3. **Notifications.** Turn them on in the app; Settings → Devices in the browser shows the phone
   with notifications on.
4. **Web page.** Open Mainloop from the app: the inbox and the chat load, not "Unreachable".
5. **Push.** Make any item that notifies (for example row 13's card); the phone gets the push, and
   tapping it opens that item.
6. **Signed approval** (if the app holds an approval key): approve one privileged action from the
   phone; its readback shows the approval as "on their phone, signed with Touch ID". Combine this
   with row 13's step 3 or row 24.

**Evidence:** the TestFlight build number; screenshots of steps 1, 3, 4 and 5; the device's
registration item id; for step 6, the action id and its `approval_channel`.

**Pass:** steps 1 to 5 (step 6 when available). **Fail:** any step; record the screen and the time
so the backend log can be matched.

**Cleanup:** none: the phone stays paired. A device made only for testing is revoked under
Settings → Devices.

## Order

1. **Row 14**, any time: main and no card. It can run beside the others.
2. **Row 13**, first of the privileged proofs: it shows `command.exec` works at all. Waits on the
   owner for two cards.
3. **Row 24**, after 13. One card, and the owner's choice of database.
4. **Row 23**, after 13 (same card flow, different type). One card, the owner's choice of host;
   blocked until the deployment enables ssh and its network path.
5. **Row 3**, after 13. Three cards, the GitHub token item, perhaps the App install. Its project
   cleanup is complete only once the project-removal fix has merged.
6. **Row 16**, last: waits on #589's build approval and task 8c4d04b4, then the owner's phone. Its
   push and signed-approval steps can ride on a card from 13, 23 or 24 if the app is ready first.

## Fixes

None of the proofs above needs a code change to run. These close the gaps they show, in merge
order; each pull request merges on green alone.

1. **The owner can remove a finished project.** Needed for row 3's cleanup.
   - Docs pull request: [projects](specs/projects.md) gains "Removing a project": owner only, refused
     while the project has open tasks, workspaces or a running supervisor; it removes the project's
     rows and its supervisor, never touches GitHub.
   - Implementation pull request: `api/openapi.yaml` `DELETE /projects/{project_id}` (204, 404,
     409 with the reason), regenerated Go and TypeScript clients, the handler in `server/` (it retires the
     supervisor first, then uses the existing `DeleteProject` query), a Delete button on the project page.
     Tests: handler tests for owner-only, 409 while a task is open, idempotent second delete; the
     web test for the button.
2. **Main can read a scheduled run's executions.** Lets row 14 be proven without a screenshot.
   - One pull request: `api/mcp-tools.json` `schedule_executions {schedule_id, limit, page_token}`,
     the handler in `server/internal/mcpserver/tools_schedules.go` over the existing executions
     service, the per-role discovery tables, and [scheduled runs](specs/scheduled-runs.md). The
     manifest and the handler change together because the MCP contract check pairs them. Tests:
     `tools_schedules_test.go` against the fake kagent, a `timed_out` execution included.
3. **Optional: cluster-reach runs can take a database password.** Only if `psql` through a
   port-forward, with a password, is wanted (row 24 does not need it).
   - Docs pull request: [privileged actions](specs/privileged-actions.md) lets `secrets` go with
     `reach: cluster` and no `hosts` (the run has no internet to send them to).
   - Implementation pull request: the validation in `server/internal/privileged/toolbox.go`, the
     pod's secret mount for cluster reach in `toolboxkube.go`, tests in `toolbox_test.go`.
4. **Not planned: `lan:<host>` reach for the toolbox.** Row 23 runs its diagnostics on a LAN host
   instead. Revisit only if a needed tool exists nowhere on the allowlisted hosts.

## Decisions

Decided on 2026-11-30:

- **Who issues the requests.** A `[proof]` child cannot request privileged actions or schedules.
  The supervisor that dispatches the proofs issues rows 13, 23, 24 and 3; main issues row 14's
  schedules. If the supervisor's Agent is not in `MAINLOOP_LOCKED_AUTO_AGENTS`, main issues them.
- **Row 24's database.** The dev instance's Postgres in `mainloop-dev`, read-only, provided it is
  not in `executor.dataNamespaces`.
- **Row 23's host.** The router, if it has `ping`, `nslookup` and `curl`; else the NAS.
- **Row 3's project row.** Run row 3 now and accept the leftover project row until the
  project-removal fix lands.

Still open, for the owner:

- **Row 3's GitHub token.** A token that can create and delete repositories under `oldsj`, in the
  `kubernetes` vault and not on the guard list. Recommended: a fine-grained token with
  Administration write on all repositories, used only for this, deleted afterwards.

## Results

None yet.
