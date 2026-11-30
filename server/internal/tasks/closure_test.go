package tasks_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
)

// closedPR makes the task's pull request #number read closed on GitHub, with the body text the
// observation stored.
func (r *rig) closedPR(task string, number int, state, body string) {
	r.t.Helper()
	attempt, _ := r.attemptOf(task)
	sum := sha256.Sum256([]byte(body))
	raw, err := json.Marshal(api.TaskPRDescription{
		AttemptId: attempt, Branch: r.str(`SELECT checkout_branch FROM tasks WHERE id = $1`, task), ByteLength: len(body),
		Digest: hex.EncodeToString(sum[:]), Excerpt: body, FetchedAt: time.Now(), HeadSha: strings.Repeat("a", 40),
		PrNumber: number, Repository: "o/p1",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`UPDATE tasks SET pr_number = $2::int, pr_url = 'https://github.com/o/p1/pull/' || $2::text, pr_repository = 'o/p1',
		pr_head_sha = repeat('a', 40), pr_state = $3, pr_description = $4 WHERE id = $1`, task, number, state, raw)
}

// closedChild is a supervisor's code child that reported completed and waits on a pull request
// that was closed without merging.
func (r *rig) closedChild() (parent, supSession, child string) {
	r.t.Helper()
	parent, supSession, child, kid := r.reportingChild()
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "done", dbstate.OutcomeCompleted)); err != nil {
		r.t.Fatal(err)
	}
	r.finishTurns()
	r.closedPR(child, 7, "closed", "Add the feature")
	return parent, supSession, child
}

// A closed pull request nothing replaced goes to the task's supervisor to decide, once, and nothing
// reaches the owner: the task keeps waiting, with the closure recorded as the supervisor's.
func TestClosedPullRequestGoesToTheSupervisor(t *testing.T) {
	r := newRig(t)
	_, supSession, child := r.closedChild()

	r.sweep(r.svc.CompleteSweep())
	if got := r.str(`SELECT state FROM task_pr_closures WHERE task_id = $1 AND pr_number = 7`, child); got != "supervisor" {
		t.Fatalf("closure state = %q, want supervisor", got)
	}
	if r.taskStatus(child) != "waiting" || r.taskReason(child) != "publication" {
		t.Fatalf("task = %s/%s; the supervisor decides, not the sweep", r.taskStatus(child), r.taskReason(child))
	}
	r.eventually("supervisor told", func() bool {
		r.finishTurns()
		return r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1
			AND content LIKE '%its pull request #7 was closed without merging%'
			AND content LIKE '%task_cancel%' AND content LIKE '%I suggest: cancel%'`, supSession) == 1
	})

	// Repeated sweeps tell it nothing new.
	r.sweep(r.svc.CompleteSweep())
	r.sweep(r.svc.CompleteSweep())
	if n := r.count(`SELECT count(*) FROM task_event_deliveries WHERE pr_closure_id IS NOT NULL`); n != 1 {
		t.Fatalf("closure notices = %d, want 1", n)
	}
	if n := r.count(`SELECT count(*) FROM task_pr_closures WHERE task_id = $1`, child); n != 1 {
		t.Fatalf("closures = %d, want 1", n)
	}

	// A new pull request that closes later is decided again.
	r.closedPR(child, 9, "closed", "Retry")
	r.sweep(r.svc.CompleteSweep())
	if n := r.count(`SELECT count(*) FROM task_pr_closures WHERE task_id = $1 AND state = 'supervisor'`, child); n != 2 {
		t.Fatalf("supervisor closures = %d, want 2", n)
	}
}

// A supervisor that has ended cannot decide: the closure becomes the owner's, which the attention
// sweep then raises. One whose supervisor has ended before it looks is the owner's from the start
// (a task with no parent, main's own delegation, is the same).
func TestClosedPullRequestWithoutALiveSupervisorIsTheOwners(t *testing.T) {
	t.Run("the supervisor ends after being told", func(t *testing.T) {
		r := newRig(t)
		parent, _, child := r.closedChild()
		r.sweep(r.svc.CompleteSweep())
		r.exec(`UPDATE tasks SET status = 'cancelled', reason = NULL WHERE id = $1`, parent)
		r.sweep(r.svc.CompleteSweep())
		if got := r.str(`SELECT state FROM task_pr_closures WHERE task_id = $1`, child); got != "owner" {
			t.Fatalf("closure state = %q, want owner", got)
		}
	})
	t.Run("the supervisor has already ended", func(t *testing.T) {
		r := newRig(t)
		parent, _, child := r.closedChild()
		r.exec(`UPDATE tasks SET status = 'cancelled', reason = NULL WHERE id = $1`, parent)
		r.sweep(r.svc.CompleteSweep())
		if got := r.str(`SELECT state FROM task_pr_closures WHERE task_id = $1`, child); got != "owner" {
			t.Fatalf("closure state = %q, want owner", got)
		}
		if n := r.count(`SELECT count(*) FROM task_event_deliveries WHERE pr_closure_id IS NOT NULL`); n != 0 {
			t.Fatalf("closure notices = %d, want none", n)
		}
	})
}

// A closed pull request that its own body says was superseded completes the task, linked to the
// replacement, with nobody asked.
func TestClosedPullRequestSupersededByItsOwnBodyCompletesTheTask(t *testing.T) {
	r := newRig(t)
	_, supSession, child := r.closedChild()
	r.closedPR(child, 7, "closed", "Closed: superseded by #10, which has the same change.")

	r.sweep(r.svc.CompleteSweep())
	if r.taskStatus(child) != "completed" {
		t.Fatalf("task = %s/%s, want completed", r.taskStatus(child), r.taskReason(child))
	}
	if state, by := r.str(`SELECT state FROM task_pr_closures WHERE task_id = $1`, child),
		r.count(`SELECT superseded_by FROM task_pr_closures WHERE task_id = $1`, child); state != "superseded" || by != 10 {
		t.Fatalf("closure = %s by %d", state, by)
	}
	summary := r.str(`SELECT summary FROM task_reports WHERE task_id = $1 AND request_id = 'superseded:7'`, child)
	if !strings.Contains(summary, "superseded by #10 (https://github.com/o/p1/pull/10)") {
		t.Fatalf("report summary = %q", summary)
	}
	if n := r.count(`SELECT count(*) FROM task_event_deliveries WHERE pr_closure_id IS NOT NULL`); n != 0 {
		t.Fatalf("the supervisor was asked about a decided task: %d notices", n)
	}
	// The supervisor reads the outcome like any other report of its child.
	r.eventually("supervisor told of the completion", func() bool {
		r.finishTurns()
		return r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '%superseded by #10%'`, supSession) == 1
	})

	// A repeat changes nothing.
	r.sweep(r.svc.CompleteSweep())
	if n := r.count(`SELECT count(*) FROM task_reports WHERE task_id = $1 AND request_id = 'superseded:7'`, child); n != 1 {
		t.Fatalf("superseded reports = %d", n)
	}
}

// Another task in the same tree whose newer pull request refers to the closed one replaced it. A
// pull request that does not refer to it, or one in another tree, did not.
func TestClosedPullRequestReplacedInTheTreeCompletesTheTask(t *testing.T) {
	r := newRig(t)
	_, supSession, child := r.closedChild()

	// An unrelated pull request of a sibling does not count.
	sibling := r.codeChild(r.agentOf(supSession), "other")
	r.eventually("sibling provisioned", func() bool { return r.opState(sibling) == "completed" })
	r.closedPR(sibling, 8, "open", "A different feature, see #3.")
	r.sweep(r.svc.CompleteSweep())
	if r.taskStatus(child) != "waiting" {
		t.Fatalf("task = %s: an unrelated sibling pull request replaced it", r.taskStatus(child))
	}

	// A sibling pull request, newer, open, that supersedes #7 does.
	r.closedPR(sibling, 10, "open", "Supersedes #7, which was closed.")
	r.sweep(r.svc.CompleteSweep())
	if r.taskStatus(child) != "completed" {
		t.Fatalf("task = %s/%s, want completed", r.taskStatus(child), r.taskReason(child))
	}
	if got := r.count(`SELECT superseded_by FROM task_pr_closures WHERE task_id = $1`, child); got != 10 {
		t.Fatalf("superseded by %d, want 10", got)
	}
}
