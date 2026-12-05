# Git read transport (Go server)

Status: **superseded** (2026-12-05). No Git proxies: agents clone from GitHub directly with a gateway-injected GitHub App installation token on their first turn. See [re-scope decisions](../../ROADMAP.md#decisions). The code below still exists until a later phase removes it.

Earlier status: implemented in `server/`, not proven live. The push policy is in `docs/specs/push-gate.md`;
this file covers the read side only. Pushes (`git-receive-pack`) go through the separate
push gate on port 8004.

## What it does

A workspace's agent clones and fetches its repository through `mainloop-git-read`, never from
GitHub directly and never with a GitHub credential. `mainloop serve-git` listens on port 8003
for reads and streams the Git smart-HTTP
upload-pack protocol to GitHub using a GitHub App installation token that stays inside the
server.

Routes (anything else is refused):

- `GET /<owner>/<repo>.git/info/refs?service=git-upload-pack`
- `POST /<owner>/<repo>.git/git-upload-pack`
- `GET /health`, `GET /ready` (probes)

## Other repositories (public, same owner)

A workspace may also read the public repositories of its own repository's owner, for example
`oldsj/workflows` from a project in `oldsj`, to look up a tag with `git ls-remote --tags`, read a
README or copy a file. The proxy fetches those with no credential at all (no installation token,
and not the capability): GitHub itself decides whether the repository is public, and answers
401, 403 or 404 for a private or absent one, which the proxy reports as `repository_denied` with
no way to tell the two apart. Owners are compared case-insensitively; a repository under any other
owner is `repository_denied` before GitHub is asked. Writes are unchanged: only the project's own
repository can be pushed, through the push gate, and `git-receive-pack` is refused on every route.

Not supported: private sibling repositories, and repositories of other owners (for example a
third-party action). Reading a private sibling would need an explicit per-project allow list; none
exists yet. GitHub API lookups (releases, issue text) are not proxied either; `git ls-remote` and a
clone cover tags and file contents.

## Capability

Each workspace gets one read capability: a bearer token (`Authorization: Bearer ml_…`) issued
through the existing credential service as kind `git_read`, stored in an immutable Secret via
`k8ssecrets`, and referenced from the session by `gittransport.Reference`, which derives the
Secret name from the workspace id alone, so it can be built without issuing anything. Only the token hash is
stored. The capability is valid only while its credential is published, its `git_enrollments` row
is published and the session is live, and it names exactly one repository (`owner/name`,
compared case-insensitively) and one workspace. That repository is the only one read with an
installation token; the public same-owner reads above carry none.

Lifecycle follows the reconcile rule: `Enroller.Enroll` writes a `planned` enrollment row,
issues the credential (idempotent), then marks the row `published`. A replay or an interrupted
run resumes without a second credential. The capability is revoked with the workspace: the credential
service revokes the `git_read` credential when the session ends and deletes its Secret, and a
sweep marks the enrollment revoked. There is no separate revoke call. No database lock is held across Kubernetes or GitHub calls.

## Refusals

Errors are plain text `<code> <request_id>`, with no upstream text.

| Case                                                                                               | Status | Code                                                                                     |
| -------------------------------------------------------------------------------------------------- | ------ | ---------------------------------------------------------------------------------------- |
| Host not in the allowlist                                                                          | 404    | (host guard)                                                                             |
| Missing, malformed, revoked or ended-session capability                                            | 401    | `authentication_required`                                                                |
| Repository under another owner, or a same-owner repository GitHub does not serve anonymously       | 403    | `repository_denied`                                                                      |
| `git-receive-pack`, in path or `service`                                                           | 403    | `push_not_served`                                                                        |
| Unknown path or service, wrong method or query                                                     | 403    | `path_invalid`, `route_denied`                                                           |
| Repeated header                                                                                    | 403    | `duplicate_header`                                                                       |
| Routing or override headers (`Forwarded`, `X-Forwarded-*`, `X-Actor*`, `X-Session*`, `Upgrade`, …) | 403    | `routing_header`                                                                         |
| Wrong content type, `Git-Protocol` other than versions 0, 1, 2, a body on discovery                | 403    | `content_type`, `git_protocol`, `http_framing`                                           |
| Content-Encoding other than identity or gzip                                                       | 403    | `http_compression`                                                                       |
| Body over the cap (256 MiB on the wire or inflated)                                                | 413    | `body_limit`                                                                             |
| Invalid gzip                                                                                       | 400    | `body_invalid`                                                                           |
| GitHub unavailable, app not installed, unexpected answer                                           | 503    | `upstream_unavailable`, `repository_unavailable`, `upstream_refused`, `upstream_invalid` |

Towards GitHub the proxy sends only the installation token (contents:read, scoped to the one
repository; nothing for a public sibling read), the Git protocol header and a fixed content type. It does not follow redirects, and
it drops any response that is not a 200 with the exact Git media type or that reflects the token
in a header or in the body. The guard matches the raw token, the Basic credential and the
base64 fragment determined by the token at each byte alignment, including unpadded encodings,
encodings with other bytes before or after the token, and forms split across reads. A token split
by pkt-line framing, or an incomplete token/encoded fragment at the end of a response, is not
caught. This is a reflection guard, not a general decoder of upstream data.
A path must be the canonical spelling: `/<owner>/<repo>.git/...` with no doubled `.git`.

When a response is cut off or an upstream call fails, the server logs the request id, the refusal
code and known sentinel names or other error types (never error text). A mid-stream abort is logged before the connection
is cut.

Routing-header refusals include `Via`, `X-Real-IP`, `X-Envoy-*` and underscore spellings of
`X-Forwarded-*`, compared case-insensitively. No client routing header is sent to GitHub. The push
gate refuses the same set; the Host, route and header policy lives in `server/internal/gitroute`.
The 60-second idle watchdog starts before upload and resets on response reads; upload and the
wait for the first response byte share that initial bound. There is no per-capability or listener
concurrency cap; admission limits need a separate capacity policy.

Gzip request bodies are accepted and inflated under the same size cap.

## Configuration

- `GIT_TRANSPORT_ENABLED` (default false) and the GitHub App settings turn the read listener on.
  Otherwise `serve-git` answers every request with 501 and needs no database or GitHub
  connection.
- Allowed Hosts: `mainloop-git-read.<namespace>.svc.cluster.local` (read) and
  `mainloop-git-push.<namespace>.svc.cluster.local`; probes are exempt.
- The enrollment sweep is registered with the API server's reconciler, in a cluster only.

## Proven and not proven

Proven by tests: a real `git clone` and `git fetch` through the proxy (and a clone of a public sibling that reaches
the upstream with no `Authorization`, with private, absent and other-owner repositories refused alike) against a local bare
repository served by `git http-backend` behind a fake GitHub token check, with scratch PostgreSQL
and a fake Kubernetes client; every refusal above; revocation with the workspace; idempotent and
resumable issuance; and the token-reflection guard in `internal/github`.

Not proven: any run against github.com, a deployed image or manifests, or a live agent session.
The workspace create enrolls the workspace and sends the credential reference with the session
(see `workspaces.md`); that path is proven against the fake kagent and Kubernetes client only.

## Schema notes

`git_publications.workspace_id` is plain text, not a foreign key: the ledger outlives the
workspace, so deleting a session is never blocked by its publications. The table carries the
reconcile claim columns (`attempts`, `next_attempt_at`, `lease_owner`, `lease_until`) and a claim
index over `pending`, `dispatching` and `unknown`, for the push slice.
