package tasks

import (
	"context"
	"fmt"
	"strings"

	"github.com/oldsj/mainloop/server/internal/agentcontext"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/ownerinstructions"
	"github.com/oldsj/mainloop/server/internal/ownermemory"
	"github.com/oldsj/mainloop/server/internal/projectcontext"
)

// DelegatedBrief is the first message a task's agent receives: the role and tool guidance, then
// the brief as the delegator wrote it, then the owner's instructions and memory sections (owner, ""
// when there are none), then the project's instructions and memory sections (project, "" when it has none), then
// the shared guidance for working in Mainloop. It reads from owner-wide to project-specific, so
// the more specific section comes later. The stored brief is not changed; this is only what
// reaches the agent.
func DelegatedBrief(role dbstate.AttemptRole, mode dbstate.TaskMode, brief, owner, project string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the Mainloop task %s. First call `whoami`, then `task_get` with its task_id.", role)
	if mode == dbstate.TaskModeCode {
		b.WriteString(" Do the work, run what `get_verification` says (CI runs the rest), then `git push` the task branch: push once, not after every commit." +
			" With `dev_sync`, try the pushed head on the project's staging target first: hold the lease (`dev_lease_acquire`), `dev_sync` that SHA until it settles," +
			" and go on only on `succeeded` with `result.health_ok` true, else fix, push and sync again; then `dev_lease_release`, put the sync id in `evidence_refs`, and re-sync after any push." +
			" Then `open_pull_request`, call `watch_checks` with `reviews` and end your turn. After three failed rounds on one check or review, report `outcome=blocked`." +
			" If CI fails a test your change does not touch but it passes locally, push one empty commit to rerun CI and say so in your report." +
			" With no CI, run every check and propose a starter workflow." +
			" Once CI is green, `merge_pull_request` (subject to policy); on `approval_required`, use `merge_pull_request_with_approval` or report missing approval tooling as a blocker.")
	} else {
		b.WriteString(" Do the assigned coordination work; you have no repository authority.")
	}
	switch {
	case role == dbstate.AttemptChild:
		b.WriteString(" You cannot delegate: report a plan, or work that needs more tasks, as outcome `completed` with the plan in the summary," +
			" and your parent supervisor delegates it; never `blocked` for work you cannot dispatch.")
	case mode == dbstate.TaskModeCoordination:
		b.WriteString(" A child's report with a plan or a request for dispatch is yours to `delegate` (leave `model` and `effort` unset: the owner's session defaults apply)." +
			" Ask the owner only for owner decisions.")
	}
	// One owner item per cause: a worker never asks the owner itself (docs/specs/delegation.md).
	switch role {
	case dbstate.AttemptChild:
		b.WriteString(" If you are otherwise blocked, `report` outcome `blocked` naming the blocker, with no `owner_action`: your supervisor answers it or asks the owner once for all its workers.")
	case dbstate.AttemptSupervisor:
		b.WriteString(" Your workers' blockers reach you as reports: answer what you can (`follow_up`), and when several share a cause raise one `owner_action` report for them all.")
	}
	b.WriteString(" Then `report` with task_id, attempt_id, outcome, evidence_refs and a stable request_id.")
	b.WriteString("\n\n## Assigned work\n")
	b.WriteString(brief)
	b.WriteString("\n\n")
	if owner != "" {
		b.WriteString(owner)
		b.WriteString("\n")
	}
	if project != "" {
		b.WriteString(project)
		b.WriteString("\n")
	}
	b.WriteString(agentcontext.Guidance)
	if mode == dbstate.TaskModeCode {
		b.WriteString("\n## Workspace environment\n" +
			"- The workspace is a sandbox: prefer fewer, larger commands.\n" +
			"- Keep `SSL_CERT_FILE`, `SSL_CERT_DIR` and `NODE_EXTRA_CA_CERTS` as set; only allowlisted hosts are reachable.\n" +
			"- With a cache image, caches live under `/opt/cache` (`GOCACHE`, `GOMODCACHE`, `pnpm_config_store_dir`); use them as set and do not move them.\n" +
			"- You may run as root but cannot install OS packages.\n")
	}
	return b.String()
}

// StandingGuidance follows a standing supervisor's brief on every attempt: what it is and how it
// works (docs/specs/project-supervisor.md).
const StandingGuidance = "## Standing supervisor\n" +
	"You are this project's standing supervisor, the middle of three layers: main sends you work and you report to main; " +
	"the workers and reviewers you `delegate` report to you and cannot delegate.\n" +
	"- You never complete. When a batch of work is done, `report` outcome `completed` with a summary and end your turn; " +
	"the next message wakes you. Report `blocked`, never `failed`.\n" +
	"- Hand code to workers (`delegate` mode `code`) and manage them with the task tools; arm a loop or end your turn rather than poll.\n" +
	"- A worker's report that holds a plan or asks for dispatch is yours to act on: `delegate` it. Leave `model` and `effort` unset unless the work needs otherwise, so the owner's session defaults apply (planning and workers differ).\n" +
	"- Project work reaches you as messages. Do not bounce a plan back to main or the owner; ask the owner only for a decision.\n"

// attemptBrief renders the brief an attempt's agent receives. Every task carries the owner's
// instructions as of the version pinned on the attempt by its first render, and the owner's active
// memory as of the owner memory sequence pinned the same way; a task with a
// project also carries the project's instructions and active memory as of the version and memory
// sequence pinned the same way, so a resend of the brief carries the same text. A retry's or
// reassign's attempt also gets a continuation note after the brief; see [continuation].
func (s *Service) attemptBrief(ctx context.Context, q *dbq.Queries, a dbq.TaskAttempt, t dbq.Task) (string, error) {
	instructions, err := ownerinstructions.ForAttempt(ctx, q, a.ID, t.OwnerID)
	if err != nil {
		return "", err
	}
	lines, err := ownermemory.ForAttempt(ctx, q, a.ID, t.OwnerID)
	if err != nil {
		return "", err
	}
	project := ""
	if t.ProjectID != nil {
		in, err := projectcontext.ForAttempt(ctx, q, a.ID, *t.ProjectID)
		if err != nil {
			return "", err
		}
		memory, err := projectcontext.MemoryForAttempt(ctx, q, a.ID, *t.ProjectID)
		if err != nil {
			return "", err
		}
		project = projectcontext.Section(in)
		if m := projectcontext.MemorySection(memory); m != "" {
			if project != "" {
				project += "\n"
			}
			project += m
		}
	}
	brief := t.Brief
	if t.Mode == dbstate.TaskModeCode && t.ProjectID != nil && t.CheckoutBranch != nil {
		p, err := q.GetProject(ctx, *t.ProjectID)
		if err != nil {
			return "", err
		}
		base := p.DefaultBranch
		if t.CheckoutRef != nil && *t.CheckoutRef != "" {
			base = *t.CheckoutRef
		}
		exempt := s.RulesetExempt != nil && s.RulesetExempt(p.Owner, p.Name)
		brief += "\n\n" + CheckoutSection(p.HTMLURL, *t.CheckoutBranch, base, p.DefaultBranch, exempt)
	}
	if t.Standing {
		brief += "\n\n" + StandingGuidance
	}
	if note, err := continuation(ctx, q, a, t); err != nil {
		return "", err
	} else if note != "" {
		brief += "\n\n" + note
	}
	return DelegatedBrief(a.Role, t.Mode, brief, ownerSections(ownerinstructions.Section(instructions), ownermemory.Section(lines)), project), nil
}

// ownerSections joins the owner's instructions and memory sections, either of which may be "",
// instructions first: the more specific memory comes later and wins.
func ownerSections(instructions, memory string) string {
	if instructions != "" && memory != "" {
		return instructions + "\n" + memory
	}
	return instructions + memory
}

// CheckoutSection tells a code task's agent to clone the repository and make its branch on its
// first turn (docs/specs/agent-git.md). Git reaches GitHub with the App installation token infra's
// egress adds, so the agent sets up no credentials; the default branch's ruleset refuses a direct
// push, so the work lands only through a pull request. A ruleset-exempt project (exempt) has no
// such ruleset, and its agent may push straight to its default branch.
func CheckoutSection(repoURL, branch, base, defaultBranch string, exempt bool) string {
	land := "Commit and push only to that branch; the default branch takes changes only through a pull request. "
	refused := "A push refused for permission means the project's Git is read-only until its default branch has a ruleset; report it as a blocker.\n"
	if exempt {
		land = "This project is exempt from the default-branch ruleset: you may push straight to `" + defaultBranch +
			"` when the task asks for it; otherwise commit and push to that branch. "
		refused = "Report a push refused for permission as a blocker.\n"
	}
	return "## Repository\n" +
		"On your first turn, clone `" + repoURL + ".git` into `/data/workspace` unless it is already checked out there, " +
		"then check out branch `" + branch + "`: fetch it if it exists on GitHub, otherwise create it from `" + base + "`. " +
		land +
		"Git reaches GitHub with a token the workspace's egress adds: do not configure credentials or remotes for it. " +
		refused
}
