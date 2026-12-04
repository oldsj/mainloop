package tasks_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/tasks"
)

// pastRuntime makes the standing supervisor's current attempt older than the runtime bound.
func (r *rig) pastRuntime(id string) (attempt string) {
	r.t.Helper()
	attempt, _ = r.attemptOf(id)
	r.exec(`UPDATE task_attempts SET created_at = now() - interval '7 hours', reopened_at = NULL WHERE id = $1`, attempt)
	return attempt
}

// busyKagent gives a session a kagent session with a turn that is working and recording progress, so
// only the overall runtime bound catches it.
func (r *rig) busyKagent(session, ks string) {
	r.t.Helper()
	r.bindKagent(session, ks)
	r.live.set(ks, kagent.SessionLiveness{Exists: true})
	r.live.setTasks(ks, harnessTurn(time.Now(), 1, 0))
}

// A standing supervisor must always be reachable: past the runtime bound it is rolled over to a new
// attempt in a new session, with its continuation, and never blocked runtime_limit.
func TestStandingSupervisorPastItsRuntimeBoundRollsOver(t *testing.T) {
	r := newRig(t)
	r.run()
	id, session, sup := r.runningStanding()
	if _, err := r.svc.Report(context.Background(), sup, report(sup, "status", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	child := r.mustCreate(sup, tasks.CreateInput{Title: "Read the flaky test", Brief: "look into it"})
	r.eventually("worker running", func() bool { return r.taskStatus(child) == "running" })

	// Given its attempt has run past the runtime bound
	attempt := r.pastRuntime(id)

	// When the liveness sweep looks
	r.sweep(r.svc.LivenessSweep())

	// Then it is never blocked runtime_limit: it runs again on the same task, in a new session
	if got := r.state(id); got == "blocked/runtime_limit" {
		t.Fatalf("state = %s", got)
	}
	r.handedOff(id)
	_, newSession := r.attemptOf(id)
	if newSession == session {
		t.Fatal("the rollover kept the old session")
	}
	if got := r.taskStatus(child); got == "cancelled" {
		t.Fatal("the rollover cancelled the worker")
	}
	if n := r.count(`SELECT count(*) FROM task_operations WHERE task_id = $1 AND request_id = $2`, id, "standing-recover:"+attempt); n != 1 {
		t.Fatalf("rollovers = %d", n)
	}

	// And the successor's brief carries the continuation
	brief := r.firstMessage(newSession)
	for _, want := range []string{"## Continuation", "You were restarted", "Your last report (progress)", "/tasks/" + child} {
		if !strings.Contains(brief, want) {
			t.Errorf("successor brief lacks %q:\n%s", want, brief)
		}
	}

	// And the bound counts from the new attempt, so the next sweep does not roll it over again
	r.sweep(r.svc.LivenessSweep())
	if n := r.count(`SELECT count(*) FROM task_operations WHERE task_id = $1 AND kind = 'retry'`, id); n != 1 {
		t.Fatalf("restarts after another sweep = %d", n)
	}
}

// Past the hourly restart limit a rollover waits for the next sweep: nothing is blocked for the owner.
func TestStandingRolloverPastTheRestartLimitWaitsInsteadOfBlocking(t *testing.T) {
	r := newRig(t)
	// A short bound, so the attempt is past it on the sweep's clock without being older in the
	// database: the restart limit counts the successors' creation times, which must stay in the hour.
	r.svc.Limits.MaxRuntime = time.Minute
	stop := r.run()
	id, _, _ := r.runningStanding()
	for _, req := range []string{"a", "b", "c"} {
		r.restart(req, false)
		r.handedOff(id)
	}
	stop()
	_, session := r.attemptOf(id)

	// Given its attempt is past the runtime bound after three restarts this hour, busy and healthy
	r.busyKagent(session, "ks-s")
	r.setClock(time.Now().Add(2 * time.Minute))

	// When the liveness sweep looks
	r.sweep(r.svc.LivenessSweep())

	// Then it is not restarted a fourth time and not blocked: it keeps running
	if got := r.state(id); got != "running/" {
		t.Fatalf("state = %s, want running", got)
	}
	if n := r.count(`SELECT count(*) FROM task_operations WHERE task_id = $1 AND kind = 'retry'`, id); n != 3 {
		t.Fatalf("restarts = %d", n)
	}
}

// A busy, healthy session past the bound is rolled over too, not blocked.
func TestBusyStandingSupervisorPastItsRuntimeBoundIsNotBlocked(t *testing.T) {
	r := newRig(t)
	id, _ := r.liveStanding("ks-s")
	r.live.set("ks-s", kagent.SessionLiveness{Exists: true})
	r.live.setTasks("ks-s", harnessTurn(time.Now(), 1, 0))
	attempt := r.pastRuntime(id)

	r.sweep(r.svc.LivenessSweep())

	if got := r.state(id); got == "blocked/runtime_limit" || got == "running/" {
		t.Fatalf("state = %s, want it rolled over (waiting/handoff)", got)
	}
	if n := r.count(`SELECT count(*) FROM task_operations WHERE task_id = $1 AND request_id = $2`, id, "standing-recover:"+attempt); n != 1 {
		t.Fatalf("rollovers = %d", n)
	}
}

// A supervisor blocked runtime_limit before the rollover existed is lifted by anyone's follow-up, and
// neither main's follow-up nor its steer is refused runtime_limit_needs_owner.
func TestMainReachesAStandingSupervisorBlockedOnTheRuntimeLimit(t *testing.T) {
	r := newRig(t)
	r.run()
	id, _, _ := r.runningStanding()
	r.drainTurns()
	main := r.mainPrincipal()
	attempt, _ := r.attemptOf(id)
	r.exec(`UPDATE tasks SET status = 'blocked', reason = 'runtime_limit', version = version + 1 WHERE id = $1`, id)

	// When main steers it, Then it is not refused for the owner
	if _, err := r.svc.Steer(context.Background(), main, tasks.SteerInput{TaskID: id, RequestID: "s1", Text: "go on"}); err != nil {
		t.Fatalf("main's steer: %v", err)
	}

	// When main follows up, Then the bound is lifted and the runtime bound starts again
	if _, err := r.svc.FollowUp(context.Background(), main, tasks.FollowUpInput{TaskID: id, RequestID: "f1", Text: "go on"}); err != nil {
		t.Fatalf("main's follow-up: %v", err)
	}
	if got := r.taskStatus(id); got != "running" {
		t.Fatalf("status = %s, want running", got)
	}
	if r.count(`SELECT count(*) FROM task_attempts WHERE id = $1 AND reopened_at IS NOT NULL`, attempt) != 1 {
		t.Fatal("the follow-up did not restart the runtime bound")
	}
}

// An ordinary task (not a project's standing supervisor) keeps the runtime block.
func TestAnOrdinaryTaskPastItsRuntimeBoundIsStillBlocked(t *testing.T) {
	r := newRig(t)
	id, _ := r.liveTask("ks-1")
	r.exec(`UPDATE task_attempts SET created_at = now() - interval '7 hours' WHERE task_id = $1`, id)
	r.live.set("ks-1", kagent.SessionLiveness{Exists: true})
	r.sweep(r.svc.LivenessSweep())
	if got := r.state(id); got != "blocked/runtime_limit" {
		t.Fatalf("state = %s, want blocked/runtime_limit", got)
	}
}
