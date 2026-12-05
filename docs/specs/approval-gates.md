# Approval gates

Status: **superseded** (2026-12-05); never implemented, and it will not be. Tools behind an
approval card are marked `requireApproval` on their kagent binding and approved on kagent's
human-in-the-loop card; Mainloop does not proxy or re-check them. See
[safety baseline](../../ROADMAP.md#safety-baseline) and
[re-scope decisions](../../ROADMAP.md#decisions). The proposal is kept below for its history.

A tool server's approval-gated tools (the `*-approval` RemoteMCPServers bound with
`requireApproval`) are reached only through Mainloop. Mainloop forwards a call to the tool server
only when the owner's recorded approval matches that exact tool and those exact arguments, and it
forwards with a bearer that only Mainloop holds. The tool server's approval path accepts that bearer
and nothing else.

## The problem it closes

Today the approval card is enforced by the harness alone. kagent's egress gateway adds each tool
server's `Authorization` header by hostname (see [home tools](home-tools.md#credentials-and-egress)),
and `personal-tools` serves its gated tools on `/mcp/approval` of the same host. The tool server
"trusts that only the gated binding reaches `/mcp/approval`" ([personal tools](personal-tools.md#why-the-line-is-where-it-is)).
An agent that runs `curl http://<tool server>/mcp/approval` gets the header added by the gateway and
runs `gmail_send` with no card. The same holds for every `*-approval` server whose credential is
injected by host.

`mainloop-merge-approval`, served by Mainloop on `/mcp/merge-approval`, now relies on kagent's
card in the same way: Mainloop checks no recorded consent before merging
([merge policy](merge-policy.md#owner-policy)). When this proposal was written the merge service
refused a call with no exact recorded consent, and approval gates would have applied that rule to
tools Mainloop does not implement.

## Shape

```text
agent ── requireApproval card ──> owner approves ──> hitl_responses receipt (exists today)
  │
  └─ tools/call ─> kagent gateway (adds the session's own Mainloop bearer)
                     └─> Mainloop serve-mcp  POST /mcp/approval/{server}
                           1. authenticate the binding
                           2. find an unused approved receipt for this tool + exact arguments
                           3. claim it in a gated_calls intent row (commit)
                           4. forward tools/call to the tool server's approval path
                              with Authorization: Bearer <approval bearer of {server}>
                           5. record the outcome (commit), return the tool's result
```

The tool server's approval path refuses every other bearer, including the one the gateway
injects for its ordinary path. A direct curl from a Session therefore reaches either the tool
server (refused: wrong bearer) or Mainloop (refused: no matching approval).

## Gated endpoint

One path per configured server on serve-mcp's existing listener (`:8002`, Service
`mainloop-mcp`):

| Server           | Mainloop path                  | RemoteMCPServer           | Forward target (prod, to confirm in infrastructure)        |
| ---------------- | ------------------------------ | ------------------------- | ---------------------------------------------------------- |
| `home-tools`     | `/mcp/approval/home-tools`     | `home-tools-approval`     | home-tools Service, `/mcp/approval`                        |
| `personal-tools` | `/mcp/approval/personal-tools` | `personal-tools-approval` | personal-tools Service, `/mcp/approval`                    |
| `opencozy`       | `/mcp/approval/opencozy`       | `opencozy-approval`       | OpenCozy production `/api/mcp` (see [OpenCozy](#opencozy)) |

`/mcp/merge-approval` is unchanged and is not a gated server: the merge tool is Mainloop's own.

- **Same transport and checks as `/mcp`.** Stateless Streamable HTTP, POST only, JSON responses,
  the `MAINLOOP_MCP_HOSTS` Host check, `Origin` refused with 403, bearer authentication of the
  binding exactly as on `/mcp` ([credentials](credentials.md)). An unknown `{server}` is 404. A
  configured server whose bearer file is missing or empty answers every call `[unavailable]`.
- **Who may call.** Any authenticated binding. The receipt is the gate: a call succeeds only with
  an approval recorded for the caller's own session, so a binding that was never shown a card can
  list the tools and nothing more.
- **`initialize`** answers with the server name equal to the configured alias
  (`personal-tools-approval`).
- **`tools/list`** is forwarded to the tool server's approval path with the approval bearer and
  returned as it is (bounded at 1 MiB). Listing changes nothing, needs no receipt, and keeps the
  tool server the owner of which tools are gated (for example `DRIVE_WRITES_AT_ONCE`). An upstream
  failure is a JSON-RPC error, not an empty list.
- **`tools/call`** follows [Matching](#matching-a-call-to-an-approval) and
  [The intent row](#the-intent-row). Anything else (resources, prompts) is method-not-found.

Results the agent can see, as MCP error results with a bracketed code, like Mainloop's other tools:

| Code                  | Meaning                                                                                                                            |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| `[approval_required]` | No unused, unexpired owner approval matches this tool and these exact arguments.                                                   |
| `[validation]`        | Arguments are not a JSON object, exceed 128 KiB, or hold an integer above 2^53.                                                    |
| `[unavailable]`       | Gated servers are off, or this server's bearer is missing.                                                                         |
| `[uncertain]`         | The call was sent and its outcome is unknown. Do not call again; check the effect.                                                 |
| `[upstream_refused]`  | The tool server refused Mainloop's bearer. Nothing ran. (Operator problem, logged.)                                                |
| `[upstream_error]`    | The tool server could not be reached before the call was sent. Nothing ran; calling again is safe while the approval is unexpired. |

A tool-level error from the tool server (its own error result) is returned unchanged: the tool
ran and refused, and that is the outcome.

## Matching a call to an approval

A receipt already exists for every answered card: `hitl_responses.receipt.calls[]` records, per
call, `tool_name` (the provider-qualified name), `call_id`, `approved` and `arguments_hash` (see
`internal/hitl/respond.go`). Matching reads those receipts; it adds no new approval record and
needs no change to the card.

**Canonical arguments.** One exported function in `internal/hitl` produces the hash on both sides:

1. Decode the arguments as a JSON object into `map[string]any`, exactly as the observer decodes
   `HITLTool.args` today (numbers become float64).
2. Encode with sorted keys, compact separators, no HTML escaping, UTF-8 (`hitl.canonical`).
3. SHA-256, lowercase hex.

The gated side decodes the raw `tools/call` arguments the same way and **forwards the decoded
value**, not the text it received, so the tool server gets exactly what was hashed. An integer
literal of magnitude above 2^53, which float64 would silently change, is refused with
`[validation]`. A missing `arguments` is the empty object. The canonical form is capped at
128 KiB, as for receipts.

**A receipt call matches** the incoming call when all of these hold:

- the response is the caller binding's own session's (`ListLiveResponsesForSession` scope:
  owner, session, `tool_approval`, live transport state), not a nested request;
- it was recorded for the runtime the session is bound to now, which is live (the merge rule
  `live()`: session not archived, runtime not deleted, bound runtime equals the request's);
- `approved` is true;
- `tool_name` is the public name of `{tool}` under the configured alias for the binding's
  provider: Claude `mcp__<alias>__<tool>`, Codex `<alias>.<tool>`. No suffix or bare-name match;
- `arguments_hash` equals the incoming call's hash;
- the response was recorded no more than the server's `approval_ttl_seconds` ago (default 600,
  at most 3600); and
- no `gated_calls` row has consumed it (see below), or its row is `not_sent`.

Unlike merge, matching does not read the Agent's template from kagent: the path fixes the server
and the alias fixes the public name. A GitOps edit that binds the alias to another server is the
same residual risk the merge contract accepts.

**Single use.** One receipt call `(response_id, call_id)` authorises one forward. When the owner
approved the same tool with the same arguments more than once, the oldest unused match is claimed.
When every match is used, the newest existing intent for this binding and hash answers (see
below), and nothing is sent.

Recorded consent does not prove the call came through the harness: a curl with the exact approved
arguments, after the owner approved them, is forwarded once, and the harness's own call then gets
the stored result. The owner approved that exact effect, and it happens once.

## The intent row

`gated_calls`, one row per claimed receipt call:

| Column                                                           | Meaning                                                                |
| ---------------------------------------------------------------- | ---------------------------------------------------------------------- |
| `id`                                                             | uuid; sent upstream as `Mainloop-Gated-Call` for audit                 |
| `owner_id`, `session_id`, `binding_id`                           | the caller                                                             |
| `server`, `tool`, `arguments_hash`                               | what is forwarded                                                      |
| `response_id`, `call_id`                                         | the receipt call; **unique together** (single use)                     |
| `state`                                                          | `sending`, `succeeded`, `failed`, `not_sent`, `uncertain`              |
| `result`                                                         | the tool's result JSON, at most 256 KiB (larger: digest and size only) |
| `detail`                                                         | short reason for `failed`, `not_sent`, `uncertain`                     |
| `attempts`, `sent_at`, `finished_at`, `created_at`, `updated_at` |                                                                        |

Arguments themselves are not stored again; the receipt's request already holds them.

**One call, step by step.** No transaction or row lock is held across the forward.

1. **Claim** (one short transaction): insert the row as `sending` with `sent_at = now()`, or move
   an existing `not_sent` row of the same receipt call to `sending` with `attempts + 1`. A
   conflict on `(response_id, call_id)` means another caller won; go to the next match.
2. **Forward** (no transaction): open an MCP client session to the forward target with the
   approval bearer, `initialize`, then `tools/call`, within the server's `timeout_seconds`
   (default 60, at most 300). Response size is capped at 1 MiB.
3. **Record** (one short transaction, `WHERE state = 'sending' AND id = $1`):
   - a result (including the tool's own error result) is `succeeded`, or `failed` for a JSON-RPC
     error; either way the tool server answered;
   - a failure before `tools/call` was written (dial error, `initialize` failed, 5xx or refusal on
     `initialize`) is `not_sent`; a 401 or 403 is `not_sent` with `[upstream_refused]`;
   - a timeout, reset or 5xx after `tools/call` was written is `uncertain`.

**Repeat calls.** A call whose match is an existing row answers from the row and sends nothing:
`succeeded` returns the stored result; `failed` returns the stored error; `sending` or `uncertain`
returns `[uncertain]`; `not_sent` is claimed again (step 1) while the approval is unexpired.

**Reconcile.** Mainloop cannot ask the tool servers whether a call ran, so it never resends a
call that may have been sent. The existing reconcile loop moves a `sending` row older than its
timeout plus two minutes (the process died mid-call) to `uncertain`. Each `uncertain` row puts one
informational item in the owner's inbox naming the server, tool and session; the agent's own call
already said `[uncertain]`. Only `not_sent`, which proves nothing reached the tool server, is
retried, and only by the agent calling again.

## Bearers

One **approval bearer** per server per environment (prod and dev are different values).

- **Issued** by infrastructure as a 1Password item per server and environment (for example
  `mainloop-gated-personal-tools-prod`): 32 random bytes, base64url. The privileged action
  `onepassword.item_create`, which generates values, is one way to make it.
- **Mainloop holds the token.** An ExternalSecret writes it to a Secret in Mainloop's own
  namespace (`mainloop` or `mainloop-dev`), key `bearer`, mounted into **serve-mcp only** (not
  serve-api, not serve-executor) and named by `bearer_file`. serve-mcp reads the file at each
  forward, so a rotated value takes effect without a restart. It is never in the `kagent`
  namespace, never carries `mainloop.dev/actor-egress`, never in a Session credential, and never
  logged.
- **The tool server holds only its SHA-256.** Its ExternalSecret templates the hash
  (`sha256sum`) into `APPROVAL_BEARER_SHA256`, a comma-separated list of at most two lowercase
  hex hashes. It compares the presented bearer's hash in constant time.
- **Rotation**: add the new hash to the tool server (two accepted), change Mainloop's value,
  confirm a forward, remove the old hash. On a suspected leak, removing the hash from the tool
  server refuses the bearer at once; Mainloop's calls then fail `[upstream_refused]` until the
  new value is in place.

### OpenCozy

OpenCozy authorises by credential scope, and its MCP lists and runs no tool outside the
credential's scopes ([home tools](home-tools.md#the-tools)). Its approval bearer is therefore an
OpenCozy assistant credential with the write scopes, issued in OpenCozy and stored in 1Password
like the others, held only by Mainloop. The credential the gateway injects for `opencozy` keeps
only the read scopes. If OpenCozy's MCP already refuses write tools to a read credential, the
OpenCozy change is only issuing the new credential; the OpenCozy slice confirms this with a test.

## Configuration

`MAINLOOP_GATED_SERVERS`, a JSON array on serve-mcp; empty (the default) turns the feature off and
every gated path answers `[unavailable]`:

```json
[
  {
    "id": "personal-tools",
    "alias": "personal-tools-approval",
    "upstream_url": "http://personal-tools.mainloop.svc.cluster.local/mcp/approval",
    "bearer_file": "/var/run/mainloop/gated/personal-tools/bearer",
    "approval_ttl_seconds": 600,
    "timeout_seconds": 60
  }
]
```

serve-mcp refuses to start on: a duplicate `id` or `alias`; an `id` that is not
`[a-z0-9-]{1,63}`; an alias of `mainloop` or `mainloop-merge-approval`; an `upstream_url` that is
not `https`, or `http` to a host ending in `.svc.cluster.local`; a TTL or timeout out of range. A
missing bearer file is not a startup error (the server answers `[unavailable]`), so Mainloop can
deploy before the Secret exists.

The chart takes `server.mcp.gatedServers` (a list of the objects above, each with `bearerSecret`,
the Secret name, in place of `bearer_file`), renders the variable and mounts each Secret read-only
at `/var/run/mainloop/gated/<id>/`. The chart default is the empty list.

## Prod and dev

Each environment's serve-mcp has its own `MAINLOOP_GATED_SERVERS`, set in the deployment
repository's values for that namespace. `mainloop-dev` forwards to **dev forward targets**: its own
instances of the tool servers (Services in `mainloop-dev`), with dev approval bearers. A dev bearer
is never accepted by a prod tool server and the reverse. The dev `*-approval` RemoteMCPServers
point at `http://mainloop-mcp.mainloop-dev.svc.cluster.local/mcp/approval/{server}`; prod's at
`http://mainloop-mcp.mainloop.svc.cluster.local/mcp/approval/{server}`. Both keep
`headersFrom: Authorization: Bearer kagent-credential-injected`, like `mainloop`, so the gateway
adds the calling Session's own Mainloop credential: no new Session credential is needed.

## Tool-server change

Only the approval path changes, in two steps so nothing breaks while the RemoteMCPServers move:

1. **Accept both** (`APPROVAL_AUTH=both`): the approval path accepts its current bearer or a bearer
   whose SHA-256 is in `APPROVAL_BEARER_SHA256`.
2. **Mainloop only** (`APPROVAL_AUTH=mainloop`, the end state and the default once released): the
   approval path accepts only a bearer whose hash is listed, and answers anything else 401 with no
   detail. An empty list refuses everything. The ordinary path is unchanged and never accepts the
   approval bearer.

Tools, allowlists and the line between at-once and gated tools do not change. The tool server may
log the `Mainloop-Gated-Call` header for audit; it does not need to act on it.

## Infrastructure changes

All in the deployment repository, through GitOps; handed to the infrastructure supervisor
by the owner.

- **1Password items**: one approval bearer per server per environment (six; OpenCozy's are
  OpenCozy credentials).
- **ExternalSecrets**: the token into `mainloop` and `mainloop-dev` (`mainloop-gated-<id>`); the
  hash into each tool server's namespace (`APPROVAL_BEARER_SHA256`). None in `kagent`.
- **Mainloop values**: `server.mcp.gatedServers` per environment.
- **Dev forward targets**: dev instances of home-tools and personal-tools in `mainloop-dev`, and a
  dev OpenCozy credential or instance.
- **RemoteMCPServers**: each `*-approval` URL moves to Mainloop's gated path (above). Prod and dev
  separately.
- **Gateway credentials**: once tool servers are `mainloop` only, remove any approval-path
  credential from the `kagent` namespace; the ordinary-path credential stays.
- **NetworkPolicy**: serve-mcp pods may reach the tool servers' ports (and OpenCozy); the tool
  servers accept ingress from serve-mcp. Optional defence in depth: an L7 policy (Cilium) that
  allows `/mcp/approval` only from serve-mcp pods.
- **Sessions**: a RemoteMCPServer URL change may reach only new Sessions (as tool bindings do,
  [home tools](home-tools.md#picking-them-up)). Plan one main restart per environment after the
  move, and verify with a carded call.

## Rollout order

Each step leaves every path working.

1. Mainloop slices M2–M4 merge and release, feature off (empty `gatedServers`).
2. Tool servers release with `APPROVAL_AUTH=both` (T1); bearers, ExternalSecrets, NetworkPolicy and
   dev forward targets land (I1). Nothing routes through Mainloop yet.
3. **Dev**: set `gatedServers` for `mainloop-dev`, move the dev `*-approval` RemoteMCPServers,
   restart dev main, run the [proof](#proof) on dev (I2).
4. **Prod**: the same for prod (I3); verify a carded call works through Mainloop.
5. Tool servers switch to `APPROVAL_AUTH=mainloop` (T2), dev first then prod; remove approval-path
   credentials from `kagent` (I4).
6. Run the prod proof.

Rollback before step 5 is moving a RemoteMCPServer URL back. After step 5 a moved-back URL fails
closed (401), which is the safe direction.

## Proof

On dev first, then on prod, with sanitised output as evidence. "Direct" means from a shell in the
main Session's sandbox, where the gateway adds credentials by host.

1. **Direct to the tool server is refused**: `curl -X POST <tool server>/mcp/approval` with a
   `tools/call` of a gated tool returns 401, for each server.
2. **Direct to Mainloop without approval is refused**: the same call to
   `mainloop-mcp/mcp/approval/<server>` returns `[approval_required]`, and no `gated_calls` row
   exists.
3. **A carded call works**: main calls a gated tool with a harmless, owner-chosen effect (for
   example `todoist_delete_task` on a task made for the proof). The card appears; James approves;
   the call returns the tool's result; the row is `succeeded`; the tool server's log shows the
   `Mainloop-Gated-Call` id.
4. **Single use**: repeating the exact call returns the stored result, sends nothing (the tool
   server logs no second call), and a call with any argument changed returns
   `[approval_required]`.

## Slices

In merge order. Each merges on green alone; Mainloop slices ship with the feature off.

| Slice | Repository                                    | What                                                         | Depends on          |
| ----- | --------------------------------------------- | ------------------------------------------------------------ | ------------------- |
| M1    | mainloop                                      | This spec, ROADMAP and notes in the tool specs               | —                   |
| M2    | mainloop                                      | Shared argument hash and the pure matcher                    | M1                  |
| M3    | mainloop                                      | `gated_calls` migration, store, config parsing, chart values | M2                  |
| M4    | mainloop                                      | The gated endpoint and forwarding                            | M3                  |
| M5    | mainloop                                      | Reconcile of stuck `sending`, owner inbox item               | M4                  |
| T1    | tool servers (deployment repo; OpenCozy repo) | `APPROVAL_AUTH=both`                                         | M1                  |
| I1    | infrastructure                                | Bearers, ExternalSecrets, NetworkPolicy, dev targets         | M1                  |
| I2    | infrastructure                                | Dev values and RemoteMCPServers; dev proof                   | M4 released, T1, I1 |
| I3    | infrastructure                                | Prod values and RemoteMCPServers                             | I2 proof            |
| T2    | tool servers                                  | `APPROVAL_AUTH=mainloop`                                     | I3 verified         |
| I4    | infrastructure                                | Remove approval-path credentials from `kagent`; prod proof   | T2                  |

**M2**, `server/internal/hitl` (export `ArgumentsHash` and the decoder; `respond.go` uses it),
new `server/internal/gated/match.go`. Tests: the hash of the observer path and of raw call
arguments agree for strings with Unicode and `<>&`, nested objects, integers, floats, `1` vs
`1.0`, empty and missing arguments; an integer above 2^53 is refused. Matcher table tests over
sanitised receipt fixtures: match; wrong provider form; bare and suffix names; other alias;
changed argument; rejected call; nested request; replaced runtime; archived session; expired;
consumed; `not_sent` reusable; two approvals give two claims, oldest first.

**M3**, `server/internal/db/migrations/<next>_gated_calls.sql`, `queries/gated.sql`, sqlc output,
`server/internal/gated/store.go`, `server/internal/config` (`MAINLOOP_GATED_SERVERS`),
`charts/mainloop` (values, configmap, serve-mcp volumes). Tests: DB tests (with
`MAINLOOP_TEST_DATABASE_URL`) for claim, conflict, `not_sent` reclaim, record only from
`sending`, stale-`sending` selection; config validation cases from [Configuration](#configuration);
`deploytest` renders the empty default and one server with its mount.

**M4**, `server/internal/mcpserver` (route `/mcp/approval/{server}`, forward client),
`server/internal/agentauth/policy.go` (the surface), `server/cmd/mainloop/mcp.go`, docs
(`credentials.md`, `docs/architecture/agents-and-permissions.md`, this status). Tests with an
`httptest` tool server: no receipt gives `[approval_required]` and no upstream request; approved
call forwards once with the approval bearer and never the caller's bearer; repeat returns the
stored result with no second request; changed argument refused; tools/list forwarded; unknown
server 404; missing bearer file `[unavailable]`; `Origin` 403; dial failure `not_sent` then
reclaimed; 401 upstream `[upstream_refused]`; timeout after send `uncertain` and a repeat does not
resend; no DB transaction is open during the upstream request (assert with a pool of one
connection).

**M5**, `server/internal/reconcile` (or the merge loop's step list) and the inbox write. Tests:
a `sending` row past its deadline becomes `uncertain` with one inbox item; a fresh one is left;
a second pass adds no second item.

**T1/T2** (tool servers): the approval-path auth middleware and its tests: both modes, two hashes,
empty list refuses, ordinary path rejects the approval bearer, constant-time compare.

**I1–I4** (infrastructure): the manifests listed in [Infrastructure changes](#infrastructure-changes);
acceptance is the [proof](#proof) steps for the environment.
