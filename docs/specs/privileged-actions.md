# Privileged actions

Status: **removed** (2026-12-05).

Mainloop has no privileged executor. Ops writes are `requireApproval` tools on the ops-tools MCP
server in the infrastructure repository, approved on a kagent approval card. The code was removed
with phase 1 (#632). See the [re-scope decisions](../../ROADMAP.md#decisions) and the
[safety baseline](../../ROADMAP.md#safety-baseline); the former design is in this file's Git
history.
