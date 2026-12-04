package tasks_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/reconcile"
	"github.com/oldsj/mainloop/server/internal/sessions"
	"github.com/oldsj/mainloop/server/internal/tasks"
)

// reportingChild provisions a supervisor with one active code child and returns the pieces.
func (r *rig) reportingChild() (parent, supSession, child string, kid tasks.Principal) {
	r.t.Helper()
	r.run()
	parent, sup := r.supervisor()
	_, supSession = r.attemptOf(parent)
	r.finishTurns() // the supervisor's own brief turn is over
	child = r.codeChild(sup, "feat")
	r.eventually("child provisioned", func() bool { return r.opState(child) == "completed" })
	_, binding := r.attemptOf(child)
	return parent, supSession, child, r.agent(dbstate.RoleChild, binding)
}

// failOpenReports marks the ledger rows of queued report deliveries failed, as a kagent that
// rejected the message would, and returns how many it changed.
func (r *rig) failOpenReports() int {
	r.t.Helper()
	tag, err := r.pool.Exec(context.Background(), `UPDATE deliveries SET state = 'failed', detail = 'kagent refused'
		WHERE state = 'recorded' AND id IN (SELECT delivery_id FROM task_event_deliveries WHERE state = 'queued')`)
	if err != nil {
		r.t.Fatal(err)
	}
	return int(tag.RowsAffected())
}

// failOpenReportsNotSent fails the ledger rows of queued report deliveries as never sent, as the
// ledger does when kagent refused the message because the recipient could not take input, and
// makes those deliveries due now rather than at their next 2-second look, so ten sends fit the rig's
// wait. It returns how many it failed.
func (r *rig) failOpenReportsNotSent() int {
	r.t.Helper()
	var n int
	err := r.pool.QueryRow(context.Background(), `WITH failed AS (
			UPDATE deliveries SET state = 'failed', detail = $1
			WHERE state = 'recorded' AND id IN (SELECT delivery_id FROM task_event_deliveries WHERE state = 'queued')
			RETURNING id),
		due AS (UPDATE task_event_deliveries SET next_attempt_at = now() WHERE delivery_id IN (SELECT id FROM failed))
		SELECT count(*) FROM failed`,
		sessions.NotSentPrefix+"A2A error -32004: input was not accepted; retry after the session becomes available").Scan(&n)
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestNotSentReportIsResentPastTheUncertainLimit(t *testing.T) {
	// Given a child's report to its supervisor, whose session refuses input for a while
	r := newRig(t)
	_, supSession, child, kid := r.reportingChild()
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	// When the ledger fails five sends in a row as never sent
	failures := 0
	r.eventually("five not-sent failures", func() bool {
		failures += r.failOpenReportsNotSent()
		return failures >= 5
	})
	// and the sixth is delivered
	r.eventually("a sixth send", func() bool {
		return r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, supSession) == 6
	})
	r.exec(`UPDATE deliveries SET state = 'completed' WHERE state = 'recorded' AND id IN (SELECT delivery_id FROM task_event_deliveries WHERE state = 'queued')`)
	// Then the report is delivered, and the child is not blocked: nothing was ever uncertain
	r.eventually("delivery delivered", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'delivered'`) == 1
	})
	if n := r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'uncertain'`); n != 0 {
		t.Fatalf("uncertain deliveries = %d", n)
	}
	if got := r.taskStatus(child); got == "blocked" {
		t.Fatalf("child status = %s", got)
	}
	attempt, _ := r.attemptOf(child)
	if n := r.count(`SELECT count(*) FROM task_attempts WHERE id = $1 AND EXISTS (SELECT 1 FROM unnest(evidence_refs) e WHERE e LIKE 'native-delivery-failed:%')`, attempt); n != 0 {
		t.Fatal("native-delivery-failed evidence on a report that was delivered")
	}
}

func TestNotSentReportGivesUpAfterItsOwnLimit(t *testing.T) {
	// Given a child's report to a supervisor that never takes input
	r := newRig(t)
	_, supSession, child, kid := r.reportingChild()
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	// When every send fails as never sent
	failures := 0
	r.eventually("delivery uncertain", func() bool {
		failures += r.failOpenReportsNotSent()
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'uncertain'`) == 1
	})
	// Then it is sent ten times, not three, and only then is the child blocked for reconciliation
	if failures != 10 {
		t.Fatalf("sends = %d, want 10", failures)
	}
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, supSession); n != 10 {
		t.Fatalf("report messages = %d", n)
	}
	if got := r.taskStatus(child); got != "blocked" {
		t.Fatalf("child status = %s", got)
	}
	if got := r.str(`SELECT reason FROM tasks WHERE id = $1`, child); got != "reconciliation" {
		t.Fatalf("child reason = %s", got)
	}
}

func TestNotSentReportWaitsBeforeItIsSentAgain(t *testing.T) {
	// Given the default resend backoff (30 seconds first)
	r := newRig(t)
	r.svc.Limits.ResendBackoff = reconcile.Backoff{}
	_, supSession, _, kid := r.reportingChild()
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	// When the first send fails as never sent
	r.eventually("first send failed", func() bool { return r.failOpenReportsNotSent() == 1 })
	// Then the delivery is parked until the backoff has passed, rather than sent again at once
	r.eventually("resend parked", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'queued' AND next_attempt_at > now() + interval '10 seconds'`) == 1
	})
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, supSession); n != 1 {
		t.Fatalf("report messages = %d, want 1", n)
	}
}

func TestFailedDeliveryIsSentAgainThenBlocksTheTask(t *testing.T) {
	r := newRig(t)
	_, supSession, child, kid := r.reportingChild()
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	failures := 0
	r.eventually("delivery uncertain", func() bool {
		failures += r.failOpenReports()
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'uncertain'`) == 1
	})
	// Three sends, each under its own message id, then no more.
	if failures != 3 {
		t.Fatalf("sends = %d, want 3", failures)
	}
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, supSession); n != 3 {
		t.Fatalf("report messages = %d", n)
	}
	// The failure is evidence on the reporting attempt, and the task waits for review.
	attempt, _ := r.attemptOf(child)
	if n := r.count(`SELECT count(*) FROM task_attempts WHERE id = $1 AND EXISTS (SELECT 1 FROM unnest(evidence_refs) e WHERE e LIKE 'native-delivery-failed:%: kagent refused')`, attempt); n != 1 {
		t.Fatal("no native-delivery-failed evidence")
	}
	if got := r.taskStatus(child); got != "blocked" {
		t.Fatalf("child status = %s", got)
	}
	if got := r.str(`SELECT reason FROM tasks WHERE id = $1`, child); got != "reconciliation" {
		t.Fatalf("child reason = %s", got)
	}
}

func TestParentEndedAfterTheReportCancelsTheDelivery(t *testing.T) {
	r := newRig(t)
	parent, _, child, kid := r.reportingChild()
	// The parent ends between the report committing and the loop sending it. The runner is already
	// polling, so the report's delivery row is born parked (by a trigger, in the same insert) rather
	// than parked afterwards, which the loop could beat.
	r.exec(`CREATE FUNCTION park_event_delivery() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.next_attempt_at := now() + interval '1 hour'; RETURN NEW; END $$;
		CREATE TRIGGER park_event_delivery BEFORE INSERT ON task_event_deliveries
		FOR EACH ROW EXECUTE FUNCTION park_event_delivery()`)
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE tasks SET status = 'cancelled', reason = NULL, version = version + 1 WHERE id = $1`, parent)
	r.exec(`DROP TRIGGER park_event_delivery ON task_event_deliveries`)
	r.exec(`UPDATE task_event_deliveries SET next_attempt_at = now()`)
	r.eventually("delivery cancelled", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'cancelled'`) == 1
	})
	if n := r.count(`SELECT count(*) FROM deliveries WHERE id IN (SELECT delivery_id FROM task_event_deliveries)`); n != 0 {
		t.Fatalf("a message was sent to an ended parent: %d", n)
	}
	// The report itself is intact: the child's record does not depend on the recipient.
	if n := r.count(`SELECT count(*) FROM task_reports WHERE task_id = $1`, child); n != 1 {
		t.Fatalf("reports = %d", n)
	}
}

func TestBlockedReportAlsoReachesMain(t *testing.T) {
	r := newRig(t)
	_, supSession, _, kid := r.reportingChild()
	in := report(kid, "b1", dbstate.OutcomeBlocked)
	in.OwnerAction = "decide the schema"
	if _, err := r.svc.Report(context.Background(), kid, in); err != nil {
		t.Fatal(err)
	}
	r.eventually("both deliveries queued", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state IN ('queued', 'delivered') AND delivery_id IS NOT NULL`) == 2
	})
	var main string
	if err := r.pool.QueryRow(context.Background(), `SELECT session_id FROM agent_bindings WHERE role = 'main'`).Scan(&main); err != nil {
		t.Fatal(err)
	}
	if main == supSession {
		t.Fatal("main and the supervisor share a session")
	}
	got := r.str(`SELECT content FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, main)
	if !strings.Contains(got, "blocked; unverified claim") || !strings.HasSuffix(got, "Owner action needed: decide the schema") {
		t.Fatalf("main message = %q", got)
	}
	if src := r.str(`SELECT d.source FROM deliveries d JOIN session_messages m ON m.id = d.id WHERE m.session_id = $1 AND m.content LIKE '[report from%'`, main); src != "mainloop" {
		t.Fatalf("the report to main has source %q, want mainloop", src)
	}
}

func TestBusyParentGetsTheReportLater(t *testing.T) {
	r := newRig(t)
	r.run()
	parent, sup := r.supervisor()
	_, supSession := r.attemptOf(parent)
	// The supervisor's brief turn is still open, so the report waits, pending, for it to end: it is
	// not refused, not steered into the turn, and not yet a message of its own.
	child := r.codeChild(sup, "feat")
	r.eventually("child provisioned", func() bool { return r.opState(child) == "completed" })
	_, binding := r.attemptOf(child)
	kid := r.agent(dbstate.RoleChild, binding)
	if _, err := r.svc.Report(context.Background(), kid, report(kid, "r1", dbstate.OutcomeProgress)); err != nil {
		t.Fatal(err)
	}
	r.eventually("the report has been looked at and is waiting", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'pending' AND attempts > 0 AND delivery_id IS NULL`) == 1
	})
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, supSession); n != 0 {
		t.Fatalf("report messages = %d, want 0 while the turn is open", n)
	}
	if n := r.count(`SELECT count(*) FROM delivery_steers WHERE session_id = $1`, supSession); n != 0 {
		t.Fatalf("the report was steered into the open turn")
	}
	// fakeSessions runs with no kagent client, so nothing is ever actually sent; admission is as far
	// as this rig can observe. Once the supervisor's turn ends, the report is sent and admitted.
	r.finishTurns()
	r.eventually("the report is sent once the turn ended", func() bool {
		return r.count(`SELECT count(*) FROM deliveries d JOIN session_messages m ON m.id = d.id
			WHERE m.session_id = $1 AND m.content LIKE '[report from%' AND d.state = 'recorded'`, supSession) == 1
	})
}

// openTurn leaves the session with an open turn, as an owner message being answered would.
func (r *rig) openTurn(sessionID, messageID string) {
	r.t.Helper()
	if _, err := r.ses.SendToAs(context.Background(), sessions.SourceUser, sessionID, messageID, "keep going"); err != nil {
		r.t.Fatal(err)
	}
}

// Reports that arrive while the recipient's turn is open go out together as one message once it
// ends, and each keeps its own delivery row.
func TestReportsDuringAnOpenTurnAreOneMessage(t *testing.T) {
	r := newRig(t)
	_, supSession, _, kid := r.reportingChild()
	r.openTurn(supSession, uuid.NewString())
	for _, req := range []string{"p1", "p2", "p3"} {
		in := report(kid, req, dbstate.OutcomeProgress)
		in.Summary = "step " + req
		if _, err := r.svc.Report(context.Background(), kid, in); err != nil {
			t.Fatal(err)
		}
	}
	r.eventually("all three looked at and waiting", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'pending' AND attempts > 0`) == 3
	})
	// All three come due together, so one runner claims them in one go: the batch must still take
	// rows another handler holds.
	r.exec(`UPDATE task_event_deliveries SET next_attempt_at = now() + interval '200 milliseconds'`)
	r.finishTurns()
	r.eventually("all three queued", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'queued'`) == 3
	})
	if n := r.count(`SELECT count(DISTINCT delivery_id) FROM task_event_deliveries`); n != 1 {
		t.Fatalf("messages = %d, want one for the three reports", n)
	}
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[3 reports]%'`, supSession); n != 1 {
		t.Fatalf("batched messages = %d, want 1", n)
	}
	got := r.str(`SELECT content FROM session_messages WHERE session_id = $1 AND content LIKE '[3 reports]%'`, supSession)
	if i1, i2, i3 := strings.Index(got, "step p1"), strings.Index(got, "step p2"), strings.Index(got, "step p3"); i1 < 0 || i1 > i2 || i2 > i3 {
		t.Fatalf("batched message = %q, want the three reports in order", got)
	}

	// A replay of every delivery, as after a crash before the bookkeeping, sends nothing again: the
	// shared message id finds the message the first pass recorded.
	r.exec(`UPDATE task_event_deliveries SET state = 'pending', next_attempt_at = now()`)
	r.eventually("all three queued again", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'queued'`) == 3
	})
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[%report%'`, supSession); n != 1 {
		t.Fatalf("report messages after the replay = %d, want 1", n)
	}
	// Each report is delivered on its own row when the shared message is.
	r.finishTurns()
	r.exec(`UPDATE deliveries SET state = 'completed' WHERE id IN (SELECT delivery_id FROM task_event_deliveries)`)
	r.eventually("all three delivered", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'delivered'`) == 3
	})
}

// A root task's completed report reaches main: main delegated it, so it hears how it ended.
func TestCompletedRootReportReachesMain(t *testing.T) {
	r := newRig(t)
	r.run()
	_, sup := r.supervisor()
	r.finishTurns()
	in := report(sup, "done", dbstate.OutcomeCompleted)
	in.Summary = "shipped"
	if _, err := r.svc.Report(context.Background(), sup, in); err != nil {
		t.Fatal(err)
	}
	r.eventually("the report to main is queued", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE recipient_key = 'main' AND state IN ('queued', 'delivered')`) == 1
	})
	var main string
	if err := r.pool.QueryRow(context.Background(), `SELECT session_id FROM agent_bindings WHERE role = 'main'`).Scan(&main); err != nil {
		t.Fatal(err)
	}
	got := r.str(`SELECT content FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, main)
	if !strings.HasPrefix(got, "[report from task ") || !strings.Contains(got, "completed; unverified claim]\nshipped") {
		t.Fatalf("main message = %q", got)
	}
}

// A main thread that is switching provider refuses chat; a child's report to it waits in the queue
// and is delivered through the normal path once the switch has finished.
func TestAReportToAMainThatIsSwitchingProviderWaitsThenDrains(t *testing.T) {
	r := newRig(t)
	_, _, child, kid := r.reportingChild()
	if _, err := r.svc.Sessions.EnsureMain(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE agent_bindings SET main_pending = true WHERE role = 'main' AND main_released_at IS NULL`)
	in := report(kid, "b1", dbstate.OutcomeBlocked)
	if _, err := r.svc.Report(context.Background(), kid, in); err != nil {
		t.Fatal(err)
	}
	// The supervisor's copy is delivered; main's waits, with no ledger message for main.
	r.eventually("the supervisor's copy is queued", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'queued' AND delivery_id IS NOT NULL`) == 1
	})
	r.eventually("main's copy is prepared and retried", func() bool {
		return r.count(`SELECT count(*) FROM task_event_deliveries WHERE state = 'pending' AND delivery_id IS NOT NULL AND attempts > 0`) == 1
	})
	var main string
	if err := r.pool.QueryRow(context.Background(), `SELECT session_id FROM agent_bindings WHERE role = 'main'`).Scan(&main); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, main); n != 0 {
		t.Fatalf("a report reached a main that is switching: %d", n)
	}
	if got := r.taskStatus(child); got == "failed" {
		t.Fatalf("child status = %s", got)
	}

	r.exec(`UPDATE agent_bindings SET main_pending = false WHERE role = 'main' AND main_released_at IS NULL`)
	r.exec(`UPDATE task_event_deliveries SET next_attempt_at = now() WHERE state = 'pending'`)
	r.eventually("the report drains to main", func() bool {
		return r.count(`SELECT count(*) FROM session_messages WHERE session_id = $1 AND content LIKE '[report from%'`, main) == 1
	})
}

// A report that shows preview screenshots carries them to the main thread as images of its
// message, copied from the attempt's workspace.
func TestReportScreenshotsReachMainAsImages(t *testing.T) {
	r := newRig(t)
	r.run()
	root, sup := r.supervisor()
	r.finishTurns()
	_, binding := r.attemptOf(root)
	png := []byte("\x89PNG\r\n\x1a\nfictional")
	shot := uuid.NewString()
	if _, err := r.pool.Exec(context.Background(), `INSERT INTO preview_screenshots
		(id, owner_id, session_id, request_id, port, path, viewport, media_type, width, height, data, size_bytes)
		SELECT $1, owner_id, $2, 'shot-1', 3000, '/menu', 'mobile', 'image/png', 780, 1688, $3, $4 FROM tasks WHERE id = $5`,
		shot, binding, png, len(png), root); err != nil {
		t.Fatal(err)
	}
	in := report(sup, "done", dbstate.OutcomeCompleted)
	in.Summary, in.ScreenshotIDs = "the menu page", []string{shot}
	if _, err := r.svc.Report(context.Background(), sup, in); err != nil {
		t.Fatal(err)
	}
	r.eventually("the report to main is sent", func() bool {
		return r.count(`SELECT count(*) FROM session_messages m JOIN agent_bindings b ON b.session_id = m.session_id
			WHERE b.role = 'main' AND m.content LIKE '[report from%'`) == 1
	})
	got := r.str(`SELECT m.content FROM session_messages m JOIN agent_bindings b ON b.session_id = m.session_id
		WHERE b.role = 'main' AND m.content LIKE '[report from%'`)
	if !strings.Contains(got, "Screenshots: 1") {
		t.Errorf("main message = %q", got)
	}
	if n := r.count(`SELECT count(*) FROM message_images i JOIN session_messages m ON m.id = i.message_id
		JOIN agent_bindings b ON b.session_id = m.session_id
		WHERE b.role = 'main' AND i.session_id = m.session_id AND i.media_type = 'image/png' AND i.data = $1
		AND i.screenshot_id = $2`, png, shot); n != 1 {
		t.Errorf("main message carries %d screenshot images, want 1", n)
	}
}

// A report whose screenshot's image expired before it went out is still delivered, without that
// image.
func TestAReportWithAnExpiredScreenshotIsDeliveredWithoutIt(t *testing.T) {
	r := newRig(t)
	r.run()
	root, sup := r.supervisor()
	r.finishTurns()
	_, binding := r.attemptOf(root)
	shot := uuid.NewString()
	if _, err := r.pool.Exec(context.Background(), `INSERT INTO preview_screenshots
		(id, owner_id, session_id, request_id, port, path, viewport, media_type, width, height, data, expired_at, size_bytes)
		SELECT $1, owner_id, $2, 'shot-1', 3000, '/menu', 'mobile', 'image/png', 780, 1688, NULL, now(), 100 FROM tasks WHERE id = $3`,
		shot, binding, root); err != nil {
		t.Fatal(err)
	}
	in := report(sup, "done", dbstate.OutcomeCompleted)
	in.Summary, in.ScreenshotIDs = "the menu page", []string{shot}
	if _, err := r.svc.Report(context.Background(), sup, in); err != nil {
		t.Fatal(err)
	}
	r.eventually("the report to main is sent", func() bool {
		return r.count(`SELECT count(*) FROM session_messages m JOIN agent_bindings b ON b.session_id = m.session_id
			WHERE b.role = 'main' AND m.content LIKE '[report from%'`) == 1
	})
	if n := r.count(`SELECT count(*) FROM message_images`); n != 0 {
		t.Errorf("message images = %d, want 0", n)
	}
}
