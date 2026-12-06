# Git publication authority

Status: **removed** (2026-12-05).

Mainloop no longer gates pushes. Agents push their task branch straight to GitHub with a refreshed
GitHub App token, and a default-branch ruleset, where a repository has one, is GitHub's guard; see [Agent Git](agent-git.md)
and the [re-scope decisions](../../ROADMAP.md#decisions).
