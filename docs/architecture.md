# How Mainloop works

Mainloop keeps project conversations, agent work, and workspace state together. The control
plane stores messages and delivery state; native Claude Code and Codex sessions run as kagent
Sessions. Branch workspace Sessions have their own git checkout. Mainloop uses attention as a compute
budget: active workspaces run, while kagent puts inactive ones to sleep until they are used again.

Production has run the Go/React stack since 2026-10-12. This page describes the code in this
repository. Labels: **implemented** means the code path exists and is tested, mostly against
fakes; **proposed** means it does not exist yet; **measured** means a number was observed, and
nothing here is measured unless it says so. What each feature has proven live is in its spec
under [`docs/specs/`](specs/); this page does not repeat those lists.

## System overview

```mermaid
flowchart LR
  person["Browser or phone"] --> app["React app"]
  app <--> api["Go server (serve-api)"]
  api --> data[("PostgreSQL<br/>messages, deliveries, workspace state")]
  api -->|"agent turns (A2A) and Sessions"| kagent["kagent gateway"]
  person -->|tailnet preview URL| preview["Mainloop preview proxy"]
  preview --> router["Substrate router"]

  subgraph workspace["One kagent Session actor per workspace"]
    runtime["Harness container<br/>checkout, native CLI, dev server"]
  end
  kagent --> workspace
  router --> workspace
```

Mainloop owns conversations, message delivery, workspace policy, and the mapping from native
sessions to workspaces. kagent runs the Sessions and their actors. Native agent turns go to kagent over A2A; agent sessions keep their
native session identity, history, and tools. The preview proxy checks the
owner and allowed ports before sending traffic through the router.

## Attention and parking

Think of workspace compute like foveated rendering in VR: what needs attention is loaded and
running; the rest is parked. Here, parking is kagent's work, not Mainloop's. kagent's control
API (`kagent.api.v1`, Substrate 1.0) has no suspend or resume call: kagent suspends an idle
Session's Actor itself, after its own quiesce delay, and wakes it on use. Mainloop never asks for
either.

```mermaid
stateDiagram-v2
  [*] --> Running: workspace created
  Running --> Asleep: kagent's quiesce delay passes with no use
  Asleep --> Running: message or preview request
```

A sleeping Session stays `READY` and shows as `running`: Mainloop does not read the runtime
association, so it does not tell asleep from awake. What wakes it is the next A2A send, or a
connection through the Substrate router (a preview request). Opening a workspace page does not wake its actor. Processes do not survive
sleep, because snapshots are data-only: the checkout is kept, but a dev server must be started
again after a wake. The workspace's `dev.idle_timeout_minutes` is still stored and returned but is
no longer enforced.

**One open turn per session** is enforced in PostgreSQL, not in memory. Recording a message takes
a transaction-scoped PostgreSQL advisory lock (`pg_advisory_xact_lock`) on the session's key, then decides `recorded` or `queued` from
the open deliveries in the same transaction. The REST and MCP containers both write the ledger,
so the in-process lock only orders work inside one process.

No sleep or wake latency has been measured against kagent, and the behaviour above is implemented
and tested with fakes only on this API. The live checks that are still owed are listed in
`docs/specs/workspaces.md`.

## Sending a message

```mermaid
sequenceDiagram
  actor Owner
  participant UI as React app
  participant Mainloop as Go server (serve-api)
  participant DB as PostgreSQL
  participant Kagent as kagent gateway
  participant Agent as Native agent session

  Owner->>UI: Send a message
  UI->>Mainloop: Submit message
  Mainloop->>DB: Record message and delivery under workspace lock
  Mainloop->>Kagent: Create the Session on first use
  Mainloop->>Kagent: A2A SendStreamingMessage (messageId = delivery id)
  Kagent->>Agent: Run the turn in the native session
  Agent-->>Kagent: Task status and artifacts
  Kagent-->>Mainloop: Stream of task events
  Mainloop-->>UI: session:progress frames while the turn runs (not stored)
  Mainloop->>DB: Save delivery outcome and the mirrored reply
  Mainloop-->>UI: session:message event on /events
  UI->>Mainloop: Re-read the conversation
```

The app holds one server-sent event stream (`GET /events`, [live updates](specs/events.md)). A
`session:progress` frame carries the whole live state of the running turn (text so far, status,
tool calls) and is not stored; a stored `session:message` event says the reply landed and the app
reads it through the normal endpoint. Events only announce changes. While the stream is down the
app polls, and with it open a poll is a slower safety net.

Recording the delivery before connecting gives Mainloop a stable delivery to reconcile if a
connection drops. kagent keeps no event cursor, so after a drop or restart Mainloop reads the
current task (`GetTask`, or the first event of `SubscribeToTask`) and replaces its projection
with it. `KAGENT_SEND_NOT_ACCEPTED` is retried with the same `messageId`; any other uncertain
outcome is resolved by finding the task that holds that `messageId`, never by sending again.

Mainloop calls kagent as its own Kubernetes ServiceAccount: the pod mounts a projected token
for the audience `kagent-invocation`, which kagent verifies by TokenReview (its principal is
the ServiceAccount's UID, so recreating the ServiceAccount changes who owns the Sessions). With
`KAGENT_CONTROL_TOKEN_FILE` naming that file, the backend validates a bounded token file at
startup and rereads it for every lifecycle, discovery and A2A request and reconnect, so the
kubelet's rotation is picked up. It sends only a bearer Authorization header, and requires
`KAGENT_USER_ID=mainloop` as the expected principal. Auth refusals are service configuration
failures: they never mean a Session was deleted, and cannot cause replacement or turn resend.
Unknown delivery still requires observation. With the token file unset, the legacy
`x-user-id: KAGENT_USER_ID` behaviour is kept; changing that legacy identity loses access to
existing Sessions.

The chart's `kagentControlAuth.enabled` wires this, and the production values and the
deployment's kagent run with it on (kagent in `service-token` mode, with a policy naming the
Agents and credential Secrets Mainloop may use). The control bearer is backend-only, separate
from provider authentication and per-binding MCP grants; see [credentials](specs/credentials.md).
A genuine NOT_FOUND or deleted Session can still be replaced on the next message under the
existing lifecycle rules.

## Development workspaces and previews

A workspace is a kagent Session created with a checkout request (repository, ref, branch, depth).
The request is stored and resent unchanged if the Session is replaced. A workspace declares its
preview ports and idle timeout. Archiving a session or deleting the workspace deletes its kagent
Session.

```mermaid
flowchart LR
  browser["Browser"] --> url["Preview URL<br/>port--workspace--preview.domain"]
  url --> proxy["Mainloop preview proxy<br/>owner and port checks"]
  proxy --> router["Substrate router<br/>CONNECT actor-upstream:port"]
  router --> actor["Session actor<br/>dev server"]
```

The preview URL is `https://<port>--<workspace>--preview.<domain>`. The preview proxy checks that
the workspace is the configured owner's and that the port is declared, then reaches the Session's actor
through the router. The tunnel target is the actor named in the Session's runtime association
when kagent reports one, then the actor its A2A authority names, and otherwise kagent's stable Actor name
(`session-<kagent session id, lower case>` in `KAGENT_ACTOR_ATESPACE`). The proxy asks kagent to
wake nothing: the `CONNECT` through the router is what wakes a sleeping Actor. A Session that is
not `READY` gets the "waking up" page (`503`, `Retry-After: 2`) and the router is not contacted.
A preview of a just-woken workspace can fail until the agent has started the dev server again, so
previews work only while the workspace is awake, in practice during a turn. A project's preview
ports (`GET`/`PUT /projects/{project_id}/preview-ports`) are copied to each workspace created
without its own.

The router connection (previews) is the one place Mainloop talks to
Substrate itself, over mutual TLS. [AGENTS.md](../AGENTS.md) says the Substrate workspace adapter
is being removed: do not extend this path, and do not add another workspace runtime.

## Isolation and known gaps

- Preview CONNECT traffic goes through the Substrate router over mutual TLS: the
  backend presents a pod certificate whose SPIFFE ID must be on the router's allow-list, and
  verifies the router against the servicedns trust bundle. The router knows nothing of owners or
  ports; those checks live in Mainloop. The backend reaches Substrate only through this path.
- Workspace lifecycle and preview have fake-backed and Postgres-backed tests. Sleep and wake on
  the current kagent API (`kagent.api.v1`, Substrate 1.0) are tested with fakes only, and no
  sleep or wake latency has been measured. [Workspaces](specs/workspaces.md) lists what is
  verified live and what is not.
- The Agent Harness's git origins are a kagent installation setting.

## Glossary

| Term          | Meaning                                                                              |
| ------------- | ------------------------------------------------------------------------------------ |
| **Session**   | A kagent Session: one native agent conversation and the actor it runs in.            |
| **Workspace** | The git checkout a Session is created with, plus its preview ports and idle timeout. |
| **Actor**     | The Substrate sandbox kagent runs a Session in.                                      |
| **Router**    | Substrate's control path for connecting Mainloop to an actor.                        |
| **Park**      | kagent puts an idle Session's Actor to sleep; the next use wakes it.                 |

## Agent tools and network isolation

Superseded (2026-12-05): this section describes the code today. MCP identity is already the kagent Actor JWT. The Git proxies, push gate and per-binding Git `ml_` bearers are being replaced by a gateway-injected GitHub App token and branch rulesets; Mainloop holds no credential custody under the [safety baseline](../ROADMAP.md#safety-baseline). See [re-scope decisions](../ROADMAP.md#decisions).

A workspace agent holds no GitHub credential and no Kubernetes credential. It reaches Mainloop
through three listeners and nothing else of ours. Substrate is not part of this path: kagent runs
the Session, and Mainloop's tools are ordinary HTTP services the actor calls.

| Listener           | Container, port   | Service (port 80)                        | What it serves                                                       |
| ------------------ | ----------------- | ---------------------------------------- | -------------------------------------------------------------------- |
| REST API           | `backend`, 8000   | `mainloop-backend`                       | The owner's API. Agents hold no credential for it.                   |
| MCP                | `mcp`, 8002       | `mainloop-mcp`                           | Stateless Streamable HTTP tools at `/mcp` and `/mcp/merge-approval`. |
| Git read, Git push | `git`, 8003, 8004 | `mainloop-git-read`, `mainloop-git-push` | Smart-HTTP fetch, and a push gate.                                   |

All three are one image and one pod (`mainloop-backend`) rendered by the Helm chart. Implemented.

**Credentials.** MCP uses the Substrate Actor JWT: kagent's `RemoteMCPServer` `actorJwt` has
Substrate's egress gateway inject it for the Mainloop MCP origins, and the MCP listener verifies it
against Substrate's issuer (`https://idp.ate-system.svc`) and requires its Actor to be the binding's
current kagent Session, whose session must still be live. Mainloop issues and stores nothing for
MCP. Implemented; tested with a fake JWKS, not measured against a live kagent. Git read and Git
push still use per-binding `ml_` bearers: Mainloop keeps only their SHA-256, publishes each as an
immutable Secret in the `kagent` namespace before it creates the kagent Session, and passes the
Session a reference to the Secret, not the bearer. kagent's egress proxy attaches the header when
the actor calls the named origin. Revoking a binding revokes its Git credentials in the same
transaction, and every Git request is checked against the current credential, so a cached bearer
stops working at once, whether or not the Secret is deleted yet. Mainloop needs only `create` and
`delete` on these Secrets. Details and the revoke and cleanup rules are in
[credentials](specs/credentials.md). Implemented. The injection itself is kagent's and is not
measured here.

**MCP.** An actor sees only the tools its role and grant allow, from one table recorded in
[`api/mcp-tools.json`](../api/mcp-tools.json). The merge tools are off unless
`MAINLOOP_MERGE_TOOLS_ENABLED` is `true`; the approval variant is served alone on
`/mcp/merge-approval`, bound with `requireApproval`, so the owner approves it. Implemented.

**Git.** Reads stream upload-pack to GitHub with a repository-scoped GitHub App installation
token (`contents: read`) that never leaves the server; a workspace may also read public
repositories of its own repository's owner, with no credential. Pushes go through a gate that
accepts one create or fast-forward of the task's own branch with a `contents: write` token, and
`git-receive-pack` is refused on the read route. Both are off in the chart
(`GIT_TRANSPORT_ENABLED`, `PUSH_GATE_ENABLED`; disabled listeners refuse traffic) and on in the
dev and production deployments. Enrollment is a durable intent row: Mainloop freezes the
references before the Session is created, publishes the Secrets after a fresh `GetSession`, and
fences unresolved pushes by owner, repository and branch across restarts. Implemented; see
[git transport](specs/git-transport.md) and [Git authority](specs/push-gate.md).

**Switching the main provider.** An idle switch rotates the main thread's credential identity and
keeps the product session, child ownership and report routing. The old native Session is left to
kagent (it sleeps), recorded in `main_native_history`, and the new one is created from a
persisted contract pinned with the Agent reference. Chat is blocked and reports are held during
preparation; the owner repeats the same selection to recover an interrupted switch, which
resumes from the pinned contract whatever the catalog now admits. One main binding holds the
`main_owner_id` slot at a time; `native_bindings.main_user_id` records historical main
membership separately. Implemented; see [chat](specs/chat.md#selecting-the-main-provider).

**Network.** The cluster needs a CNI that enforces NetworkPolicy; the default Kind CNI does not.
The chart renders three policies on the backend pod: `mainloop-backend-ingress` (the peers a
deployment lists, which in production is the actor egress proxy on 8002 plus the gateway's peer
for 8000, added by the deployment), `mainloop-git-ingress` (only `ate-system` pods labelled
`app=atenet-egress`, on 8003 and 8004) and one for metrics. The hop from the egress proxy to
Mainloop is cleartext, so the policy is what keeps it private: never expose the MCP or Git
Services outside the cluster, and prove blocked connections fail on a policy-enforcing cluster.
An earlier joint proof (a native agent calling MCP through the gateway, and blocked connections)
passed on a Cilium cluster; it was not repeated on Kind.

**The REST API authenticates every caller.** Reachability is not identity: `serve-api` verifies
the owner's Pocket ID token, a device-signed request, or an allowed ServiceAccount token, in
`off`, `observe` or `enforce` mode. The chart defaults to `observe`; the dev and production
deployments set `enforce`. See [authentication](specs/authentication.md). Port 8000 should still
admit only the frontend and the gateway.

**Who owns what.** The chart renders the backend, frontend, policies and the optional database,
canary and screenshot pieces. The deployment repository owns the kagent Agents,
Harnesses and WorkerPools, the Role that lets `mainloop-backend` create and delete Secrets in
`kagent`, the `mainloop` RemoteMCPServer (an example is in `k8s/integrations/kagent/`), and the
policies that let the backend reach kagent and the router. RBAC cannot restrict dynamic creates
by name or label; admission policy can restrict writes. Mainloop picks a kagent Agent by role
(main, supervisor, code task or workspace, coordination child); the settings, defaults and
harnesses are in [Agents and permissions](architecture/agents-and-permissions.md#the-agents).

kagent measures a Session's idle time from its last A2A event (previews do not count), so a
workspace has its own Agent with an idle TTL that fits. Main and child templates bind the
`mainloop` MCP server; a standalone workspace Agent has no Mainloop tool identity.

## Repository layout

The sections above describe the implemented code. The migration and its direction are in
[ROADMAP.md](../ROADMAP.md#implementation-direction-implemented).

| Path                                               | Role                                                                                                      |
| -------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| `api/`                                             | Wire contract (`openapi.yaml`) and the MCP tool manifest. Go and TypeScript types are generated from it.  |
| `server/`                                          | Go server, one binary: `serve-api`, `serve-mcp`, `serve-git`, `migrate` and operator commands.            |
| `web/`                                             | React app (Vite) and its static server (`web/serve`).                                                     |
| `backend/`, `models/`, `frontend/`, `packages/ui/` | Retired Python and SvelteKit code, replaced by `server/` and `web/`. Git history before `e776537` has it. |

Durable work runs as a Postgres reconciler; DBOS is removed. Each side effect is an intent row with an
explicit state and an idempotency key, and no database lock is held across network I/O. Deployment
changes are image and commit pin bumps applied through GitOps.
