# Git read transport (Go server)

Status: **removed** (2026-12-05).

Mainloop no longer serves or proxies Git reads. Agents clone straight from GitHub with a
gateway-injected GitHub App token; see [Agent Git](agent-git.md) and the
[re-scope decisions](../../ROADMAP.md#decisions).
