# Production deployment

[`charts/mainloop`](../charts/mainloop) deploys a single-owner production instance: the server and web app, an optional CloudNativePG database, and the server's settings as values. It contains no domains, gateway wiring or credential sources; the deployment supplies those (see [Site contract](#site-contract)), so the same chart serves any cluster that provides the prerequisites. [`ci/production-values.yaml`](../charts/mainloop/ci/production-values.yaml) is a complete production values file, and the render tests in `server/internal/deploytest` check it.

Native sessions run as kagent harness Agents on Substrate, so the cluster needs kagent and Substrate before Mainloop can serve a turn. The chart does not install either.

## What the chart renders

| Resource                                                         | Notes                                                                                                                                                   |
| ---------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Namespace (`createNamespace`), ServiceAccount `mainloop-backend` | The backend's own identity; cross-namespace grants are outside the chart                                                                                |
| ConfigMap `mainloop-config`                                      | Non-secret settings shared by the server containers (`config`). A checksum of it on the backend pod template rolls the pods when it changes             |
| Deployment `mainloop-backend`                                    | initContainer `migrate` runs `mainloop migrate up`. Two containers from the server image: `backend` (`serve-api`, :8000) and `mcp` (`serve-mcp`, :8002) |
| Deployment `mainloop-frontend`                                   | The web image: a static Go server (`web/serve`) on :3000                                                                                                |
| Services                                                         | `mainloop-backend` (8000), `mainloop-mcp` (80 to 8002), `mainloop-frontend` (3000)                                                                      |
| NetworkPolicies                                                  | `mainloop-backend-ingress` (`networkPolicy.backendIngress`)                                                                                             |
| Role `mainloop-git-token-<namespace>` (`gitToken.enabled`)       | In `gitToken.namespace` (default `kagent`): `get`, `update`, `patch` on the agent Git token Secret by name, bound to `mainloop-backend`                 |
| `Cluster/mainloop-pg` (`database.cnpg.enabled`)                  | Single-instance CNPG database. The server connects to `mainloop-pg-rw` directly, with credentials from the generated `mainloop-pg-app` Secret           |

The production values add `strategy: Recreate` (one pod at a time, no surge), read `mainloop-config` and `mainloop-site` only (`importSecretEnv: false`, no whole-Secret import), take the frontend `ORIGIN` from `mainloop-site`, and replace the backend ingress list so only `ate-system` `atenet-egress` reaches `:8002`.

The backend runs as one replica. Live turn progress is held in memory and shared by the delivery loop and the API (`server/internal/progress`), so a second replica would need a channel between them first. Production therefore sets `server.priorityClassName` to a PriorityClass that ranks above ordinary apps. When the backend's node is drained or full, the pod can then preempt one of those apps instead of staying Pending. The chart does not create the class: it is cluster-wide, and the deployment repository owns it.

There is no replica hold, archive, backup or staged-promotion machinery.

## Site contract

The chart needs these objects in the release namespace. Any deployment can provide them; the Argo composition for this cluster lives in the infrastructure repository.

| Object                    | Keys                                                                                                  | Used for                                                                                                                                                                                                                                                                                                             |
| ------------------------- | ----------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ConfigMap `mainloop-site` | `FRONTEND_DOMAIN`, `API_DOMAIN`, `FRONTEND_ORIGIN`, `MAINLOOP_OWNER_ID`, `SUBSTRATE_PREVIEW_BASE_URL` | Server CORS, Host guard and owner scoping; the preview host (`<port>--<workspace>--preview.<base host>`); the frontend's `ORIGIN`                                                                                                                                                                                    |
| Secret `mainloop-secrets` | `agent-token-key`, `github-app-id`, `github-app-private-key`                                          | Server GitHub App access (set both App values or neither); key for per-binding agent tokens, read by the API and MCP containers                                                                                                                                                                                      |
| Secret `mainloop-pg-app`  | `username`, `password`                                                                                | Generated by CNPG                                                                                                                                                                                                                                                                                                    |
| Secret `ghcr-secret`      | dockerconfigjson                                                                                      | Image pulls                                                                                                                                                                                                                                                                                                          |
| Gateway routes            | frontend `:3000`, API `:8000`, wildcard preview host `:8000`                                          | Never `:8002`. The preview wildcard must match exactly one label under the base host: with base `https://preview.example.test`, previews are `<port>--<workspace>--preview.preview.example.test`, so route and certify `*.preview.example.test`. Keep it off any wildcard that also covers the frontend or API hosts |
| NetworkPolicy peer        | gateway pods to backend `:8000`                                                                       | Added as its own policy, since the production values replace the default ingress list. The gateway's labels belong to the cluster                                                                                                                                                                                    |
| Images                    | `ghcr.io/oldsj/mainloop-backend`, `ghcr.io/oldsj/mainloop-frontend`                                   | Pinned by digest in each published chart version ([below](#production-changes-are-gitops-only))                                                                                                                                                                                                                      |

### GitHub App permissions

The App named by `github-app-id` needs these repository permissions, and an installation on each
project's repository:

| Permission        | Access      | Used for                                                                     |
| ----------------- | ----------- | ---------------------------------------------------------------------------- |
| Metadata          | Read        | Repository lookup, branch rules                                              |
| Contents          | Read, write | Branches and commits; squash merge; the agent Git token                      |
| Pull requests     | Read, write | `get_pull_request`; opening a pull request; reviews (`comment_pull_request`) |
| Issues            | Read, write | `get_issue`, `create_issue`, `comment_issue`; pull request comments          |
| Checks            | Read        | Check runs and suites                                                        |
| Commit statuses   | Read        | Status contexts                                                              |
| Dependabot alerts | Read        | `list_dependabot_alerts`                                                     |
| Administration    | Read        | Classic branch protection                                                    |
| Workflows         | Read, write | The agent Git token, while every covered default branch is guarded           |

Each call's token asks only for what that call needs ([pull requests](specs/pull-requests.md)). A
permission the App lacks makes only the calls that need it fail: without Issues write, `create_issue`
and `comment_issue` fail and the rest work. Adding a permission to an existing
App needs the owner of each installation to accept it on GitHub before tokens carry it.

The frontend image bakes the API URL at build time (`VITE_API_URL`); the runtime `ORIGIN` does not change it. The published image uses `/api`, the app's own origin: route `/api` on the frontend host to `mainloop-backend:8000` with the prefix stripped, ahead of the frontend. Same-origin, the gateway's sign-in covers the API calls ([authentication](specs/authentication.md#the-web-app)). For a separate API domain, build the image with that URL instead.

Cross-namespace pieces are owned by the cluster repository, not this chart: the kagent Agents named in `mainloop-config`, the Role granting `mainloop-backend` namespace-wide Secret `get/create/delete` in `kagent`, the MCP `RemoteMCPServer` (source in `k8s/integrations/kagent/`, alongside that Role; the chart does not render it), policies that let the backend reach kagent `:8083` and the Substrate router's CONNECT-over-TLS port `:8444`, and the backend's SPIFFE ID (`spiffe://cluster.local/ns/mainloop/sa/mainloop-backend`) in the router's `atenetRouter.ingressAllowedSPIFFEIDs`. Mainloop creates runtime-owned `mainloop-git-read-<id>` and `mainloop-git-push-<id>` Secrets labeled `mainloop.dev/actor-egress=true` and `mainloop.dev/purpose`; it creates no MCP Secret, because agents reach MCP with the kagent Actor JWT (`spec.actorJwt` on the `RemoteMCPServer`), which `serve-mcp` verifies with `MCP_ACTOR_JWT_ISSUER` and `MCP_ACTOR_JWT_JWKS_URL`. RBAC cannot constrain dynamic creates by name or label; admission policy can restrict writes, while prefix-scoped reads require a separate broker or authorization boundary.

The cluster repository also creates the agent Git token Secret (default `kagent/mainloop-github-app-token`, keys `token` and `git-basic`, label `mainloop.dev/actor-egress: "true"`) and the upstream EgressPolicy that injects it for `https://github.com` and `api.github.com`. Mainloop only updates that Secret, through the chart's `mainloop-git-token-<namespace>` Role, and cannot create it. See [Agent Git](specs/agent-git.md).

## Production changes are GitOps-only

Argo CD (or any GitOps tool) renders the published chart with the deployment's values. The repository has no Make target that applies, restarts or resets anything in a production cluster. To ship a change:

1. Merge to `main`. The `Publish images` workflow pushes `linux/arm64` images tagged with the first seven characters of the commit SHA.
2. Its `chart` job then packages `charts/mainloop` as `oci://ghcr.io/oldsj/charts/mainloop`, version `0.1.<workflow run number>` and app version `<sha7>`, with both image digests written into the chart's values. It renders the chart and pushes only if both digests appear. Run numbers only grow, so a re-run or a late run of an older commit never outranks a newer chart.
3. The deployment repository pins the chart by exact version in Argo's `targetRevision` and moves the pin itself; no one opens a pull request here or there. Its `mainloop-chart` workflow, started by `images.yml` right after the chart publishes (it needs the secret `INFRA_DISPATCH_TOKEN`; without it the workflow's own schedule, or Renovate within four hours, finds the chart), opens `mainloop: chart 0.1.N (main <sha>, #A–#B)` for a newer chart, runs its render check on it and squash-merges it when that passes, so a release reaches production in roughly the ten minutes the publish takes plus the render (a few minutes) and Argo's sync. A failed render leaves the pull request open for a person. Renovate's chart rule, a commit straight to the default branch every four hours, stays as the fallback. The pin stays exact so that git records what runs and a revert rolls back. Details and the kill switch (`MAINLOOP_AUTOBUMP=false`) are in [GitHub automation](github-automation.md#production-pin).

A merge that changes only `docs/**`, Markdown or `ios/**` publishes no images or chart, so it does not roll production.

`GET /health` reports `revision`, the commit the running image was built from (`dev` for an unstamped build). After a release, compare it with the merged commit.

Mainloop deploys itself this way, so a bad merge can take down the thing that would fix it, and CI cannot smoke production. Every merge also restarts the backend. To roll back, pin the deployment to the previous chart version (each job summary names its version; `helm show chart oci://ghcr.io/oldsj/charts/mainloop --version <v>` shows its app version) and keep Renovate off that package until `main` is fixed, or merge the fix.

Changes to the deployment's site ConfigMap do not restart the backend by themselves, because it is read through `envFrom`; change a `server.podAnnotations` value with each site change to roll the pods.

For a local image build, use `docker build --target prod server` for the server and `docker build -f web/Dockerfile .` for the web app.

## Network boundary and preview risk

- The owner API verifies each caller itself ([authentication](specs/authentication.md)): the owner's Pocket ID token or an allowed ServiceAccount token. Reachability is not identity. `MAINLOOP_AUTH_MODE` is `observe` by default, which only logs; until a deployment sets `enforce`, reachability (the tailnet and the gateway) is still the effective access control. `MAINLOOP_OWNER_ID` scopes workspaces and previews. Do not trust `X-User-ID`.
- On `mainloop-backend-ingress`, the production values admit only the actor egress proxy, to `:8002`. The gateway's `:8000` peer comes from the deployment repository as a separate policy, because its labels are cluster-specific. Actors reach MCP only through the credential-injecting egress path. The frontend makes no server-side calls to the backend, so prod grants it nothing.
- Previews run agent-controlled code on a host that shares a registrable domain with the API. This is accepted for a single owner and is not a multi-user boundary. The server's unknown-Host 404 (except `/health`), foreign-Origin write rejection and owner scoping are the controls. Verify them through the real gateway before relying on them, together with wildcard DNS and certificate coverage and WebSocket upgrades.
- Any `NetworkPolicy` evidence needs an allowed control next to each blocked probe, and must consider every policy selecting the destination, including Cilium policies.

## Database

The `migrate` initContainer runs `mainloop migrate up` before each backend pod starts. There is no backup or restore automation here. `Cluster` PVCs follow the storage class's reclaim policy. To start over, delete the `mainloop-pg` Cluster through GitOps (removing it from the render) and let CNPG create a new one; the next `migrate up` recreates the schema. Native session state lives in kagent, not here.

## Smoke after a deploy

Run the read-only smoke in the backend container. It sends no writes and spends no quota. It authenticates with the pod's read-scoped token (`MAINLOOP_API_TOKEN_FILE`; see [authentication](specs/authentication.md#machine-callers)). The production image has no Go toolchain; the binary is at `/usr/local/bin/mainloop`:

```sh
kubectl --context <context> -n mainloop exec deploy/mainloop-backend -c backend -- \
  /usr/local/bin/mainloop smoke --read-only --kagent
```

Use an explicit context.

## Verification

```sh
helm template mainloop charts/mainloop -n mainloop -f charts/mainloop/ci/production-values.yaml
```

Check that each server container's `envFrom` lists only `mainloop-config` and `mainloop-site`; `go test ./internal/deploytest/` in `server/` asserts this and more. A repository-only render does not include the site objects above; validate the composed Application on the target cluster.
