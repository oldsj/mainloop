# Credentials

MCP identity is the Actor JWT kagent asks for (**implemented**, see [MCP identity](#mcp-identity-actor-jwt)), and agents use Git straight against GitHub with a gateway-injected App token ([Agent Git](agent-git.md)). Mainloop issues no per-Session credential and keeps no credential Secrets ([removed](#per-session-credentials-removed)). See [re-scope decisions](../../ROADMAP.md#decisions).

## MCP identity: Actor JWT

Status: **implemented** in `server/internal/agentauth` (`actorjwt.go`, `authenticate.go`) and wired into `serve-mcp`. Tested with a fake JWKS and test tokens shaped as Substrate v1.0.1 mints them (`cmd/ateapi/internal/controlapi/actor.go`); the issuer, key set path and claims were read from that source and the running cluster's configuration, not yet measured with a live agent's request.

- **Delivery.** Substrate's egress gateway (`ate-system/atenet-egress`) mints and injects the Actor JWT for the `RemoteMCPServer` resources `mainloop` and `mainloop-merge-approval` through `spec.actorJwt` (audiences `mainloop-mcp` and `kagent-agent-info`, 900-second lifetime). Agents call `/mcp` and `/mcp/merge-approval` with it in `Authorization: Bearer`; the agent never sees it. Mainloop issues nothing and writes no Secret for it.
- **Signature.** Verified against the issuer's JWKS (Substrate `ate-idp-server`, `https://idp.ate-system.svc/openid/v1/jwks`), fetched over TLS that trusts Substrate's servicedns trust bundle: RSA (RS/PS), ECDSA P-256/384/521 and Ed25519 keys; never `none` or HMAC. The key is chosen by `kid`; a token without `kid` is accepted only when the set has one key. The set is cached for 5 minutes and refetched on an unknown `kid`, at most every 15 seconds.
- **Claims.** The issuer and audience must match; `exp` is required; `nbf` and `iat`, if present, must not be in the future; 30 seconds of clock skew. The `actor.ate.dev` claim must carry the Actor's `atespace` and `actorName`, `sub` must equal `actor/<atespace>/<actorName>`, and the name must be `session-<kagent Session id>`, the Actor kagent runs a Session in. Substrate's worker-for-actor tokens carry another claim and are refused.
- **Binding.** That kagent Session id must be a binding's current `agent_bindings.kagent_session_id`, so a main thread's retired identity stops authenticating after a provider switch. Then the binding must be fresh (the session is not archived and not completed, failed or cancelled), and its role and grant must be a valid pair. Supervisor and child bindings are refused unless the process supplies a task-principal check (`Authenticator.Depth`).
- **Failure.** Any failure is a 401 with no reason given. A JWKS that cannot be fetched is a 500.
- **No per-write re-check.** Freshness is checked once per request, at authentication. A tool call already authenticated can finish its write even if the session ends meanwhile.
- **Config** (`serve-mcp` only; it refuses to start without issuer and JWKS URL): `MCP_ACTOR_JWT_ISSUER` (required; the chart defaults to `https://idp.ate-system.svc`), `MCP_ACTOR_JWT_JWKS_URL` (required; the chart defaults to `https://idp.ate-system.svc/openid/v1/jwks`), `MCP_ACTOR_JWT_AUDIENCE` (default `mainloop-mcp`), `MCP_ACTOR_JWT_CA_FILE` (extra PEM roots for the key set's TLS, re-read on each fetch). The chart mounts Substrate's `servicedns.podcert.ate.dev/identity` ClusterTrustBundle into serve-mcp and sets the CA file (`mcpActorJwt.substrateTrustBundle`, off in kind). The accepted algorithms are the asymmetric set above, whichever the key fits; the header is fixed to `Authorization`.

## MCP tools and transport

- **Tools** follow one per-actor table, shared by discovery and invocation and recorded in [`api/mcp-tools.json`](../../api/mcp-tools.json) (generated from the Go tool definitions and policy table by `go generate ./internal/mcpserver`; a Go test and the Go CI workflow check that the file is current). `/mcp` serves every tool except `merge_pull_request_with_approval`, which is alone on `/mcp/merge-approval`; the four merge tools exist only when `MAINLOOP_MERGE_TOOLS_ENABLED` is exactly `true`. An actor with no tool on the surface gets 403. The Go server implements all of them.
- **Transport** is stateless Streamable HTTP with JSON responses on `:8002`. Only POST is served on the MCP paths. The `Host` must be in `MAINLOOP_MCP_HOSTS` (default `mainloop-mcp.<MAINLOOP_NAMESPACE>.svc.cluster.local`); in a cluster startup fails if the list does not include the host agents are given as the MCP origin; `/health` is exempt. A request carrying an `Origin` header is refused with 403 on both MCP paths. Invalid arguments come back as an error result `[validation] invalid tool arguments`.

## Per-session credentials (removed)

Removed (2026-12-05). Mainloop no longer issues MCP, git-read or git-push bearers (`ml_` tokens),
publishes per-Session credential Secrets in the kagent namespace, or attaches a `SessionCredential`
to `CreateSession`; the kagent it runs on has no such field. Migration 01370 drops the
`credentials` table, and the backend needs no Secret rights in the kagent namespace for
credentials. `AGENT_TOKEN_KEY` remains only as the HMAC key for [preview](workspaces.md) grants.

## Provider authentication

Native agents authenticate to their provider through the kagent installation: the Agent's
ModelConfig holds the provider credential, and Mainloop neither stores nor injects it. Mainloop
has no credential broker, seeding, or sign-in flow.

## Attention and recovery

The native turn path does not check credentials or raise a sign-in attention item: turns go to
kagent, and a provider authentication failure surfaces as a failed task. A failed turn is not
replayed automatically. Surfacing credential health from the kagent ModelConfig condition is a
later change.

## Per-binding MCP grant

Bindings persist an `mcp_grant_kind`: `coordination` for main and coordination supervisor/child
bindings, `workspace` for new owner and coding supervisor/child workspaces, and `none` for ordinary
standalone sessions. Existing sessions are not migrated or backfilled. The Actor JWT only
identifies the binding; it does not select tools. Discovery and invocation use the binding's role
and grant together. Workspace grants expose `whoami` and scoped PR creation. Merge tools still
require the existing default-off enablement gate and the same server-side workspace scope checks.
Creation stores the selected grant and checkout before its first kagent create call; retries reuse
the persisted request. Suspending or resuming a workspace preserves its grant. Existing `agent`
bindings are not enrolled by migration.

## Mainloop control service credential

Provider authentication, Mainloop-to-kagent control authentication, and per-binding MCP
access are three separate credential classes. Provider credentials stay in kagent's
ModelConfig/Secret configuration and travel only through its provider egress integration.
Their rotation and revocation are operated in kagent, without a Mainloop login flow. Only
approved provider egress credentials may be available to actors; control credentials must
never be included in actor credential references, environment, snapshots or tools.

`KAGENT_CONTROL_TOKEN_FILE` optionally names a mounted Secret file in the Mainloop backend.
Settings and the client validate it at startup: unreadable, empty, malformed or over-4096-byte
files fail configuration. The file contains an ASCII bearer with an optional trailing newline.
Mainloop rereads it with the same size bound before every lifecycle, Agent discovery and A2A
request, including stream reconnects. Reload failure denies the call; there is no fallback.
The token is sent only as `Authorization: Bearer …` to `KAGENT_GATEWAY_URL`; `x-user-id` is
omitted. `KAGENT_USER_ID=mainloop` remains required as the expected principal. Secret bytes
are never included in settings, provider profiles, UI or API responses.

Operators must use HTTPS with server trust verification for bearer transport, mount the
whole Secret read-only without `subPath` so kubelet rotation reaches the process, and keep
both backend and controller copies outside actor-accessible Secret selectors. Enable the
kagent controller's `service-token` authentication and default-deny policy in deployment.
**Enforcement is not yet deployed:** this client support alone does not isolate actors or
turn on server enforcement. When the file setting is absent, the existing insecure mode
continues unchanged, sending `x-user-id: KAGENT_USER_ID`.

Rotate by configuring the controller to accept current and next tokens, updating the backend
file, then revoking the old controller token after new admissions succeed. New calls and
reconnects pick up rotation without restart; already admitted streams keep their admission.
Immediate stream revocation requires closing them at the trusted frontend. HTTP 401/403 and
gRPC UNAUTHENTICATED/PERMISSION_DENIED are service configuration failures, never missing
Sessions or provider sign-in requests. They do not replace Sessions or resend refused turns.
Previously uncertain delivery remains subject to observation, with no automatic resend.

MCP identity remains separate: kagent injects the Actor JWT only for the Mainloop MCP
origins, and Mainloop issues and stores nothing for it. It grants the binding's scoped tools,
never kagent control access. Neither the Actor JWT nor provider credentials may substitute for
the control credential.

## Delegated task grants

Supervisor/coordination, supervisor/workspace and child/workspace are enrolled pairs. A delegated
child/coordination binding is also task-backed; session-centric children remain available until
the task tool slice replaces that interface. MCP authentication rechecks durable current attempt,
role/depth, owner/project, exact task ancestry and, for code, the held writer generation. New
supervisor and coding-child pairs without an attempt are rejected. Parent revocation denies
child task authority.

Coordination task discovery currently exposes identity only; task-scoped delegation/report tools
arrive in the next slice. It exposes no repository tools or legacy session-completion report.
Coding supervisor/child discovery exposes identity and scoped PR tools, with merge still behind
its existing flag.

## Backend GitHub App credentials

Backend GitHub REST calls use `GITHUB_APP_ID` and `GITHUB_APP_PRIVATE_KEY`, with no
PAT or anonymous fallback. The private key is single-line standard base64 of an
unencrypted RSA PEM, validated on first use without exposing the input. Leading and
trailing ASCII whitespace is stripped from both values before validation; interior
whitespace and wrapped base64 remain invalid. The App
must be installed on each repository; installation IDs are discovered rather than
configured. Tokens stay in backend memory and are narrowed to one repository and
the endpoint's permissions. Native agents receive none of these App credentials.
See [Pull requests](pull-requests.md) for registration permissions, expiry, caching,
and the legacy issue-helper permission limitation. The agent Git token is a separate
installation token that Mainloop writes into one Secret for the gateway to inject; agents never
see it ([Agent Git](agent-git.md)).
