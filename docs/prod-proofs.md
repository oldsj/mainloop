# Production proofs

Status: **procedures written; none run yet.** This page gives the procedure for each capability that
is built but not yet proven on production. Each procedure lists the expected evidence, the pass/fail
rule, the cleanup, and how its row changes once it passes. A spec says "proven on prod on <date>"
only after its procedure here has passed (the labels are defined in
[agents and permissions](architecture/agents-and-permissions.md)).

The rows come from the owner's parity list, which compares what they do locally with what Mainloop
does on production. The list itself is kept outside this repository; the row numbers below are its
row numbers.

| Row | Capability             | Built                                                                  | On prod    | Procedure                        |
| --- | ---------------------- | ---------------------------------------------------------------------- | ---------- | -------------------------------- |
| 14  | Watches and timers     | Loops proven; [scheduled runs](specs/scheduled-runs.md) built          | loops only | [Row 14](#row-14-scheduled-runs) |
| 16  | iPhone app, end to end | [iOS app](specs/ios-app.md) on TestFlight; first pairing fixed in #589 | not proven | [Row 16](#row-16-the-iphone-app) |

Rows 3 (a new repository, ad hoc), 13 (any other command), 23 (network diagnostics from the LAN)
and 24 (`psql` to an in-cluster database) have no procedure: they ran through privileged actions,
which are removed. They wait for ops writes as `requireApproval` tools on the ops-tools MCP server
([re-scope decisions](../ROADMAP.md#decisions)).

## Rules for every proof

- **Who runs it.** Each proof is a task titled `[proof] <row>: <capability>` in the mainloop
  project, delegated by a supervisor, never a standalone root task. A child task cannot call the
  `schedule_*` tools: only main has them. So the `[proof]` task prepares the exact request, its
  **issuer** (main where noted) sends it and passes the returned ids and results back with
  `follow_up`, and the `[proof]` task checks them against this page and reports.
- **Approvals.** The owner decides every approval card. A proof that waits on a card waits on the
  owner; nobody else answers it, and a card that expires counts as a denial, not a failure of the
  proof.
- **Scope.** A proof changes production only as far as its procedure says, and its cleanup undoes
  that. Scripts are read-only unless the step says otherwise.
- **Record the build.** At the start, note the production revision (`GET /health` → `revision`,
  the sha7 of `main`). A proof proves that revision. A docs-only merge does not roll production
  ([production rollout](production-rollout.md)), so merging this page changes nothing deployed.
- **Evidence.** Ids, outputs and screenshots, never claims. Outputs are copied from the tool
  result (they are already redacted). Sanitize host addresses and
  anything private before the evidence goes into a pull request.
- **On pass**, the `[proof]` task opens one docs pull request that:
  1. moves the row in the table above to `proven on prod <YYYY-MM-DD>, <revision>`, with a link to
     the proof task;
  2. updates the status line of the spec named in the row's procedure the same way;
  3. adds a short entry under [Results](#results): date, revision, proof task link, the evidence
     ids.

  The dispatcher then marks the owner's parity list row 🟢 with the same date and link.

- **On fail**, nothing in this page changes except a Results entry with the failing step and its
  output. The dispatcher plans the fix.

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
5. **Push.** Make any item that notifies; the phone gets the push, and tapping it opens that item.

**Evidence:** the TestFlight build number; screenshots of steps 1, 3, 4 and 5; the device's
registration item id.

**Pass:** steps 1 to 5. **Fail:** any step; record the screen and the time so the backend log can
be matched.

**Cleanup:** none: the phone stays paired. A device made only for testing is revoked under
Settings → Devices.

## Order

1. **Row 14**, any time: main and no card.
2. **Row 16**: waits on #589's build approval and task 8c4d04b4, then the owner's phone.

## Fixes

None of the proofs above needs a code change to run. This closes the gap they show.

1. **Main can read a scheduled run's executions.** Lets row 14 be proven without a screenshot.
   - One pull request: `api/mcp-tools.json` `schedule_executions {schedule_id, limit, page_token}`,
     the handler in `server/internal/mcpserver/tools_schedules.go` over the existing executions
     service, the per-role discovery tables, and [scheduled runs](specs/scheduled-runs.md). The
     manifest and the handler change together because the MCP contract check pairs them. Tests:
     `tools_schedules_test.go` against the fake kagent, a `timed_out` execution included.

## Decisions

Decided on 2026-11-30:

- **Who issues the requests.** Main issues row 14's schedules.

## Results

None yet.
