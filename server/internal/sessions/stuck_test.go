package sessions_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/kagent/kagenttest"
	"github.com/oldsj/mainloop/server/internal/sessions"
)

// A turn whose kagent Session is gone must not hold the session's queue open for ever, and stop
// must be able to end it: kagent cannot run a turn on a Session it no longer has. These reproduce
// the canary's stuck session with the fake kagent: a delivery in sending with no task, kagent
// answering NotFound for the conversation, and messages queued behind it.

// failAlways makes every call with this key fail with f, for as long as a test runs.
func failAlways(srv *kagenttest.Server, key string, f kagenttest.Fault) {
	for range 5000 {
		srv.FailNext(key, f)
	}
}

func notFound() kagenttest.Fault {
	return kagenttest.Fault{RPC: &kagenttest.RPCError{
		Code: -32001, Message: "task not found", Reason: "TASK_NOT_FOUND", Domain: "a2a-protocol.org",
	}}
}

// stuckSending leaves a delivery of the main thread in sending with no task, sent to the main
// thread's current kagent Session, as a process that died mid-send leaves it, and queues one more
// message behind it. It returns the stuck delivery, the queued one and the kagent Session.
func stuckSending(e *env) (stuck, queued, ksid string) {
	e.t.Helper()
	stop := e.run()
	e.waitState(e.send("warm up"), dbstate.DeliveryCompleted)
	stop()
	ksid = e.kagentSessionID()
	stuck = e.leftBehind(dbstate.DeliverySending, "", "in flight")
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE deliveries SET kagent_session_id = $2 WHERE id = $1`, stuck, ksid); err != nil {
		e.t.Fatal(err)
	}
	queued = e.send("behind it")
	if st := e.delivery(queued).State; st != dbstate.DeliveryQueued {
		e.t.Fatalf("the next message is %s, want queued behind the open turn", st)
	}
	return stuck, queued, ksid
}

func TestASendingTurnWhoseKagentSessionIsGoneFailsAndTheQueueMoves(t *testing.T) {
	for _, c := range []struct {
		name  string
		fault kagenttest.Fault
	}{
		// kagent answers NotFound for the conversation: definite, so the turn is not looked up for ever.
		{"lookup answers not found", notFound()},
		// The lookup fails without an answer, but the Session is gone, so nothing can be running it.
		{"lookup fails", kagenttest.Fault{RPC: &kagenttest.RPCError{Code: -32603, Message: "ingress failed"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			stuck, queued, ksid := stuckSending(e)
			sends := e.sends()
			if _, err := e.other().DeleteSession(context.Background(), ksid); err != nil {
				t.Fatal(err)
			}
			failAlways(e.srv, "ListTasks", c.fault)

			e.run()
			d := e.waitState(stuck, dbstate.DeliveryFailed)
			if !strings.Contains(deref(d.Detail), "kagent session no longer exists") {
				t.Fatalf("detail %q", deref(d.Detail))
			}
			// The queued message is promoted and sent on a new Session; the stuck one is not sent again.
			e.waitState(queued, dbstate.DeliveryCompleted)
			if e.sends() != sends+1 {
				t.Fatalf("%d sends after the stuck turn, want 1", e.sends()-sends)
			}
		})
	}
}

func TestStopEndsATurnKagentDoesNotRun(t *testing.T) {
	t.Run("sending with no task, Session gone", func(t *testing.T) {
		e := newEnv(t)
		stuck, queued, ksid := stuckSending(e)
		if _, err := e.other().DeleteSession(context.Background(), ksid); err != nil {
			t.Fatal(err)
		}
		failAlways(e.srv, "ListTasks", notFound())
		sends := e.sends()

		out, err := e.svc.Stop(context.Background(), e.mainID())
		if err != nil || out != sessions.Stopped {
			t.Fatalf("stop: %v %v", out, err)
		}
		d := e.delivery(stuck)
		if d.State != dbstate.DeliveryCancelled || !strings.Contains(deref(d.Detail), "kagent session no longer exists") {
			t.Fatalf("delivery %s %q", d.State, deref(d.Detail))
		}
		if e.srv.Count("CancelTask") != 0 || e.sends() != sends {
			t.Fatal("a stop of a turn kagent does not have called kagent to cancel or send")
		}
		if st := e.delivery(queued).State; st != dbstate.DeliveryRecorded {
			t.Fatalf("the queued message is %s, want promoted", st)
		}
	})
	t.Run("sending with no task past the hold", func(t *testing.T) {
		e := newEnv(t)
		stuck, _, _ := stuckSending(e)
		if _, err := e.pool.Exec(context.Background(),
			`UPDATE deliveries SET updated_at = now() - interval '2 hours' WHERE id = $1`, stuck); err != nil {
			t.Fatal(err)
		}
		out, err := e.svc.Stop(context.Background(), e.mainID())
		if err != nil || out != sessions.Stopped {
			t.Fatalf("stop: %v %v", out, err)
		}
		if d := e.delivery(stuck); d.State != dbstate.DeliveryCancelled || !strings.Contains(deref(d.Detail), "no task for it within") {
			t.Fatalf("delivery %s %q", d.State, deref(d.Detail))
		}
	})
	t.Run("delivered whose task kagent no longer has", func(t *testing.T) {
		e := newEnv(t)
		stop := e.run()
		e.waitState(e.send("warm up"), dbstate.DeliveryCompleted)
		stop()
		mid := e.leftBehind(dbstate.DeliveryDelivered, "t-vanished", "long")
		out, err := e.svc.Stop(context.Background(), e.mainID())
		if err != nil || out != sessions.Stopped {
			t.Fatalf("stop: %v %v", out, err)
		}
		if d := e.delivery(mid); d.State != dbstate.DeliveryCancelled || !strings.Contains(deref(d.Detail), "no longer has its task") {
			t.Fatalf("delivery %s %q", d.State, deref(d.Detail))
		}
		if e.srv.Count("CancelTask") != 1 {
			t.Fatalf("%d cancels, want the one that found nothing", e.srv.Count("CancelTask"))
		}
	})
	t.Run("a recent send in flight still asks to try again", func(t *testing.T) {
		e := newEnv(t)
		stuck, _, _ := stuckSending(e)
		_, err := e.svc.Stop(context.Background(), e.mainID())
		var un *sessions.UnconfirmedError
		if !errors.As(err, &un) {
			t.Fatalf("got %v", err)
		}
		if e.delivery(stuck).State != dbstate.DeliverySending {
			t.Fatal("a stop of a send in flight changed it")
		}
	})
}
