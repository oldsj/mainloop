package hitl_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/hitl"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/reconcile"
	"github.com/oldsj/mainloop/server/internal/sessions"
	"github.com/oldsj/mainloop/server/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

// Tests in this package stay serial (no t.Parallel): this package's own job is a real-time
// hold/recheck/timeout state machine, and many tests assert specific elapsed-wall-clock
// boundaries (e.g. a send must land within a configured SendTimeout, a hold must end within one
// recheck interval) against Opts durations as short as 150ms. Running them concurrently adds
// scheduling jitter from sibling tests that crosses those margins and makes the assertions flake.

const (
	owner   = "owner-1"
	session = "sess-1"
	ksid    = "ks-1"
)

var agent = kagent.AgentRef{Namespace: "kagent", Name: "mainloop-main"}

func quiet() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

// fakeKagent is an in-memory kagent: tasks per context, scripted failures, and a record of sends.
type fakeKagent struct {
	mu      sync.Mutex
	tasks   map[string]*a2a.Task
	listErr error
	// listErrFor fails the listing of one conversation only.
	listErrFor map[string]error
	// wantAgent, when set, makes every call for another Agent fail like kagent does: it refuses a
	// conversation the calling Agent does not own.
	wantAgent *kagent.AgentRef
	getErr    error
	findErr   error
	sendErr   error
	// onSend runs inside SendHITL after the send is recorded. Nil moves the task out of
	// input-required and adds the message to its history, like a kagent that accepts.
	onSend func(f *fakeKagent, s hitl.Send) error
	// missingAgent makes AgentExists say no; agentErr makes it fail.
	missingAgent bool
	agentErr     error
	agentChecks  int
	sends        []hitl.Send
	finds        int // FindTaskForMessage calls
	lists  []listCall
	gets   int // GetTask calls
}

func newFake() *fakeKagent { return &fakeKagent{tasks: map[string]*a2a.Task{}} }

func (f *fakeKagent) put(t *a2a.Task) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tasks[string(t.ID)] = t
}

func (f *fakeKagent) task(id string) *a2a.Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tasks[id]
}

func (f *fakeKagent) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeKagent) sendCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sends)
}

// refuses is kagent's answer to an Agent that does not own the conversation.
func (f *fakeKagent) refuses(agent kagent.AgentRef) error {
	if f.wantAgent != nil && agent != *f.wantAgent {
		return &kagent.ConfigError{Msg: "kagent control service configuration failure (A2A auth refusal)"}
	}
	return nil
}

type listCall struct {
	agent     kagent.AgentRef
	contextID string
}

func (f *fakeKagent) listed(contextID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.lists {
		if c.contextID == contextID {
			n++
		}
	}
	return n
}

func (f *fakeKagent) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets
}

func (f *fakeKagent) ListWaitingTasksPage(_ context.Context, agent kagent.AgentRef, contextID, token string, limit int) ([]*a2a.Task, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, listCall{agent, contextID})
	if err := f.refuses(agent); err != nil {
		return nil, "", err
	}
	if f.listErr != nil {
		return nil, "", f.listErr
	}
	if err := f.listErrFor[contextID]; err != nil {
		return nil, "", err
	}
	var all []*a2a.Task
	for _, t := range f.tasks {
		if t.ContextID == contextID && t.Status.State == a2a.TaskStateInputRequired {
			c := clone(t)
			if n := len(c.History); n > 1 {
				c.History = c.History[n-1:] // the listing carries only the latest message
			}
			all = append(all, c)
		}
	}
	slices.SortFunc(all, func(a, b *a2a.Task) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	start := 0
	if token != "" {
		n, err := strconv.Atoi(token)
		if err != nil {
			return nil, "", &kagent.ProtocolError{Op: "list", Status: 400}
		}
		start = n
	}
	end := min(start+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[min(start, len(all)):end], next, nil
}

func (f *fakeKagent) GetTask(_ context.Context, agent kagent.AgentRef, taskID string) (*a2a.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if err := f.refuses(agent); err != nil {
		return nil, err
	}
	if f.getErr != nil {
		return nil, f.getErr
	}
	t, ok := f.tasks[taskID]
	if !ok {
		return nil, &kagent.TaskNotFound{}
	}
	return clone(t), nil
}

func (f *fakeKagent) FindTaskForMessage(_ context.Context, _ kagent.AgentRef, contextID, messageID string) (*a2a.Task, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finds++
	if f.findErr != nil {
		return nil, false, f.findErr
	}
	for _, t := range f.tasks {
		if t.ContextID != contextID {
			continue
		}
		for _, m := range t.History {
			if m.ID == messageID {
				return clone(t), true, nil
			}
		}
	}
	return nil, false, nil
}

func (f *fakeKagent) AgentExists(context.Context, kagent.AgentRef) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentChecks++
	if f.agentErr != nil {
		return false, f.agentErr
	}
	return !f.missingAgent, nil
}

func (f *fakeKagent) SendHITL(_ context.Context, agent kagent.AgentRef, s hitl.Send) error {
	f.mu.Lock()
	if err := f.refuses(agent); err != nil {
		f.mu.Unlock()
		return err
	}
	if f.sendErr != nil {
		err := f.sendErr
		f.mu.Unlock()
		return err
	}
	f.sends = append(f.sends, s)
	f.mu.Unlock()
	if f.onSend != nil {
		return f.onSend(f, s)
	}
	f.accept(s)
	return nil
}

// accept does what kagent does with a response: the task resumes and its history shows the message.
func (f *fakeKagent) accept(s hitl.Send) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[s.TaskID]
	t.History = append(t.History, userMessage(s))
	t.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
}

// userMessage is the response message as kagent keeps it in the task history.
func userMessage(s hitl.Send) *a2a.Message {
	return &a2a.Message{
		ID: s.MessageID, Role: a2a.MessageRoleUser, Extensions: []string{kagent.HITLExtension},
		Metadata: map[string]any{kagent.HITLExtension: s.Native},
	}
}

func statusMessage(id string, request map[string]any) *a2a.Message {
	return &a2a.Message{
		ID: id, Role: a2a.MessageRoleAgent, Extensions: []string{kagent.HITLExtension},
		Metadata: map[string]any{kagent.HITLExtension: request},
	}
}

func toolRequest(toolIDs ...string) map[string]any {
	tools := []any{}
	for _, id := range toolIDs {
		tools = append(tools, map[string]any{
			"id": id, "call_id": "call-" + id, "name": "run_" + id, "args": map[string]any{"cmd": "ls " + id},
		})
	}
	return map[string]any{"type": "tool_approval_request", "hint": "needs a human", "tools": tools}
}

func askRequest(id string) map[string]any {
	return map[string]any{
		"type": "ask_user_request", "id": id,
		"questions": []any{
			map[string]any{"question": "Which branch?", "choices": []any{"main", "dev"}, "multiple": false},
		},
	}
}

func waitingTask(taskID, msgID string, request map[string]any) *a2a.Task {
	return &a2a.Task{
		ID: a2a.TaskID(taskID), ContextID: ksid,
		Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: statusMessage(msgID, request)},
	}
}

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	k    *fakeKagent
	svc  *hitl.Service
	api  *hitl.API
}

func newEnv(t *testing.T, mutate ...func(*hitl.Service)) *env {
	t.Helper()
	pool := testdb.New(t).Pool
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`INSERT INTO sessions (id, user_id, title, description, prompt) VALUES ($1, $2, 'Fix the build', 'd', 'p')`,
		session, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO agent_bindings (session_id, kind, role, kagent_session_id) VALUES ($1, 'claude', 'main', $2)`,
		session, ksid); err != nil {
		t.Fatal(err)
	}
	k := newFake()
	svc := &hitl.Service{
		Pool: pool, Kagent: k, OwnerID: owner, Agent: agent, WritesEnabled: true, Log: quiet(),
		Opts: hitl.Options{
			RefreshEvery: time.Millisecond, ScanEvery: time.Millisecond, StaleAfter: time.Hour,
			UncertainRecheck: 20 * time.Millisecond, UncertainHold: time.Hour, StaleRetry: 20 * time.Millisecond,
			Lease: 600 * time.Millisecond, Concurrency: 4,
		},
	}
	for _, m := range mutate {
		m(svc)
	}
	return &env{t: t, pool: pool, k: k, svc: svc, api: hitl.NewAPI(svc)}
}

func (e *env) observe() {
	e.t.Helper()
	time.Sleep(5 * time.Millisecond) // let scan and refresh intervals elapse
	if err := e.svc.Observe(context.Background()); err != nil {
		e.t.Fatalf("observe: %v", err)
	}
}

// run starts the response loop until the test ends.
func (e *env) run() {
	e.t.Helper()
	r := reconcile.NewRunner(e.pool, quiet(), nil)
	l := e.svc.ResponseLoop()
	l.Interval = 20 * time.Millisecond
	r.Add(l)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = r.Run(ctx) })
	e.t.Cleanup(func() { cancel(); wg.Wait() })
}

func (e *env) requests() []dbq.HitlRequest {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id FROM hitl_requests ORDER BY task_id, created_at`)
	if err != nil {
		e.t.Fatal(err)
	}
	ids, err := pgxCollect(rows)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []dbq.HitlRequest
	for _, id := range ids {
		r, err := dbq.New(e.pool).GetHITLRequest(context.Background(), dbq.GetHITLRequestParams{ID: id, OwnerID: owner})
		if err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func pgxCollect(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close()
}) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) requestFor(taskID string) dbq.HitlRequest {
	e.t.Helper()
	var found []dbq.HitlRequest
	for _, r := range e.requests() {
		if r.TaskID == taskID {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		e.t.Fatalf("no request for task %s", taskID)
	}
	return found[len(found)-1]
}

func (e *env) response(id string) dbq.HitlResponse {
	e.t.Helper()
	r, err := dbq.New(e.pool).GetHITLResponse(context.Background(), dbq.GetHITLResponseParams{ID: id, OwnerID: owner})
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) waitResponse(id string, want dbstate.HITLResponseState) dbq.HitlResponse {
	e.t.Helper()
	var r dbq.HitlResponse
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r = e.response(id)
		if r.State == want && r.LeaseOwner == nil {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("response %s is %s (detail %q), want %s", id, r.State, deref(r.Detail), want)
	return r
}

// inboxUnread is the unread_count of each inbox:updated event so far, oldest first.
func (e *env) inboxUnread() []int {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(),
		`SELECT coalesce((payload->>'unread_count')::int, -1) FROM events WHERE user_id = $1 AND type = 'inbox:updated' ORDER BY id`, owner)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func approveAll(ids ...string) api.HITLDecisionInput {
	approvals := []api.ToolApproval{}
	for _, id := range ids {
		approvals = append(approvals, api.ToolApproval{Id: id, Approved: true})
	}
	return decision("act-1", api.ToolApprovalResponse{Type: api.ToolApprovalResponseTypeToolApprovalResponse, Approvals: approvals})
}

func decision(actionID string, resp any) api.HITLDecisionInput {
	in := api.HITLDecisionInput{ActionId: actionID}
	var err error
	switch r := resp.(type) {
	case api.ToolApprovalResponse:
		err = in.Response.FromToolApprovalResponse(r)
	case api.AskUserResponse:
		err = in.Response.FromAskUserResponse(r)
	}
	if err != nil {
		panic(err)
	}
	return in
}

func answer(id string, choice string) api.AskUserResponse {
	return api.AskUserResponse{
		Type: api.AskUserResponseTypeAskUserResponse, Id: id,
		Answers: []api.AskUserAnswer{{Answer: []string{choice}}},
	}
}

func receiptJSON(t *testing.T, v api.HITLView) string {
	t.Helper()
	if v.Response == nil {
		t.Fatal("view has no response receipt")
	}
	b, err := json.Marshal(v.Response)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestObserverAdoptsToolApprovalAndQuestion(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1", "t2")))
	e.k.put(waitingTask("task-b", "msg-b", askRequest("q1")))
	// A task that is not waiting, and one that waits for something that is not a HITL ask, are ignored.
	e.k.put(&a2a.Task{ID: "task-c", ContextID: ksid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}})
	e.k.put(&a2a.Task{ID: "task-d", ContextID: ksid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{ID: "m"}}})

	e.observe()

	reqs := e.requests()
	if len(reqs) != 2 {
		t.Fatalf("got %d requests, want 2", len(reqs))
	}
	a, b := e.requestFor("task-a"), e.requestFor("task-b")
	if a.Kind != dbstate.HITLToolApproval || b.Kind != dbstate.HITLAskUser {
		t.Fatalf("kinds = %s, %s", a.Kind, b.Kind)
	}
	for _, r := range reqs {
		if r.Availability != dbstate.HITLPending || r.SessionID != session || r.KagentSessionID != ksid {
			t.Fatalf("request = %+v", r)
		}
	}
	if n := e.count(`SELECT count(*) FROM attention_items WHERE state = 'open' AND source_kind = 'hitl_request' AND session_id = $1`, session); n != 2 {
		t.Fatalf("open attention rows = %d, want 2", n)
	}
	var kinds []string
	rows, err := e.pool.Query(context.Background(), `SELECT kind FROM attention_items ORDER BY kind`)
	if err != nil {
		t.Fatal(err)
	}
	kinds, err = pgxCollect(rows)
	if err != nil || !slices.Equal(kinds, []string{"approval", "question"}) {
		t.Fatalf("attention kinds = %v, %v", kinds, err)
	}
	events := e.count(`SELECT count(*) FROM events WHERE user_id = $1 AND type = 'inbox:updated'`, owner)
	if events < 2 {
		t.Fatalf("inbox:updated events = %d, want at least 2", events)
	}
	var lastCount int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT (payload->>'unread_count')::int FROM events WHERE type = 'inbox:updated' ORDER BY id DESC LIMIT 1`).Scan(&lastCount); err != nil || lastCount != 2 {
		t.Fatalf("last unread_count = %d, %v", lastCount, err)
	}

	// The same ask seen again is not a new request and publishes nothing.
	e.observe()
	if n := len(e.requests()); n != 2 {
		t.Fatalf("requests after second pass = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM events WHERE type = 'inbox:updated'`); n != events {
		t.Fatalf("events grew from %d to %d on a no-op pass", events, n)
	}

	view, err := e.svc.View(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Answerable || !view.WritesEnabled || view.Request.Availability != api.HITLProjectionAvailabilityPending {
		t.Fatalf("view = %+v", view)
	}
	if view.Context.Title == nil || *view.Context.Title != "Fix the build" {
		t.Fatalf("context = %+v", view.Context)
	}
	ids, err := e.svc.SessionRequests(context.Background(), session)
	if err != nil || len(ids) != 2 {
		t.Fatalf("session requests = %v, %v", ids, err)
	}
	if _, err := e.svc.SessionRequests(context.Background(), "nope"); !errors.Is(err, hitl.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
	st, err := e.svc.Status(context.Background())
	if err != nil || st.PendingTaskCount != 2 || st.OldestTaskCheck == nil {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestRespondSendsOnceAndDuplicateReturnsSameReceipt(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1", "t2")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()

	ctx := context.Background()
	first, err := e.svc.Respond(ctx, req.ID, approveAll("t1", "t2"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Response == nil || first.Answerable {
		t.Fatalf("view after respond = %+v", first)
	}
	if len(first.Response.Calls) != 2 || first.Response.Calls[0].Approved == nil || !*first.Response.Calls[0].Approved {
		t.Fatalf("receipt calls = %+v", first.Response.Calls)
	}
	e.waitResponse("act-1", dbstate.HITLAccepted)
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}
	sent := e.k.sends[0]
	if sent.MessageID != first.Response.OutboundMessageId || sent.TaskID != "task-a" || sent.ContextID != ksid {
		t.Fatalf("send = %+v, receipt = %+v", sent, first.Response)
	}
	if _, ok := sent.Native["reviewed_context"]; ok {
		t.Fatalf("native response carries reviewed_context: %v", sent.Native)
	}

	dup, err := e.svc.Respond(ctx, req.ID, approveAll("t1", "t2"))
	if err != nil {
		t.Fatal(err)
	}
	if receiptJSON(t, dup) != receiptJSON(t, first) {
		t.Fatalf("duplicate receipt differs:\n%s\n%s", receiptJSON(t, dup), receiptJSON(t, first))
	}
	time.Sleep(100 * time.Millisecond)
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends after duplicate = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM hitl_responses`); n != 1 {
		t.Fatalf("responses = %d, want 1", n)
	}

	// The request is answered once the next pass reads the resumed task, or at once when accepted.
	e.observe()
	if got := e.requestFor("task-a").Availability; got != dbstate.HITLAnswered {
		t.Fatalf("request availability = %s, want answered", got)
	}
	if n := e.count(`SELECT count(*) FROM attention_items WHERE state = 'open'`); n != 0 {
		t.Fatalf("open attention rows after answer = %d", n)
	}
	// An answered request is history: the session no longer lists it, but its view says when it was
	// asked and when it was decided.
	if ids, err := e.svc.SessionRequests(ctx, session); err != nil || len(ids) != 0 {
		t.Fatalf("session requests after answer = %v, %v", ids, err)
	}
	if first.RequestedAt == nil || first.RequestedAt.IsZero() || first.DecidedAt == nil || first.DecidedAt.IsZero() {
		t.Fatalf("view times = %v, %v", first.RequestedAt, first.DecidedAt)
	}
	// A repeat after the request is final still reads back the receipt.
	again, err := e.svc.Respond(ctx, req.ID, approveAll("t1", "t2"))
	if err != nil || receiptJSON(t, again) != receiptJSON(t, first) {
		t.Fatalf("repeat after answer: %v", err)
	}
	if again.TransportState == nil || *again.TransportState != "accepted" {
		t.Fatalf("transport state = %v", again.TransportState)
	}
}

func TestRespondAnswersQuestion(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-b", "msg-b", askRequest("q1")))
	e.observe()
	req := e.requestFor("task-b")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, decision("act-q", answer("q1", "dev"))); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-q", dbstate.HITLAccepted)
	native := e.k.sends[0].Native
	if native["type"] != "ask_user_response" || native["id"] != "q1" {
		t.Fatalf("native = %v", native)
	}
}

func TestSendTimeoutIsUncertainAndNeverResent(t *testing.T) {
	e := newEnv(t)
	e.k.onSend = func(*fakeKagent, hitl.Send) error { return context.DeadlineExceeded }
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()

	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	r := e.waitResponse("act-1", dbstate.HITLUncertain)
	if r.Detail == nil {
		t.Fatal("uncertain response has no detail")
	}
	// Several rechecks pass; kagent never shows the message, so the row stays uncertain and nothing
	// is sent again.
	time.Sleep(250 * time.Millisecond)
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d, want exactly 1", n)
	}
	if got := e.response("act-1").State; got != dbstate.HITLUncertain {
		t.Fatalf("state = %s, want uncertain", got)
	}
	view, err := e.svc.View(context.Background(), req.ID)
	if err != nil || view.Answerable || view.TransportState == nil || *view.TransportState != "uncertain" {
		t.Fatalf("view = %+v, %v", view, err)
	}
	if view.Response == nil || view.TransportDetail == nil || *view.TransportDetail == "" {
		t.Fatalf("an uncertain answer keeps its receipt and says why: %+v", view)
	}
	// Another answer is refused while the first one is unresolved.
	_, err = e.svc.Respond(context.Background(), req.ID, decision("act-2", api.ToolApprovalResponse{
		Type: api.ToolApprovalResponseTypeToolApprovalResponse, Approvals: []api.ToolApproval{{Id: "t1", Approved: false}},
	}))
	if !errors.Is(err, hitl.ErrConflict) {
		t.Fatalf("second answer err = %v, want conflict", err)
	}

	// The message turns out to have arrived: the next pass sees it and accepts, without a send.
	e.k.set(func() {
		task := e.k.tasks["task-a"]
		task.History = append(task.History, userMessage(e.k.sends[0]))
		task.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
	})
	e.waitResponse("act-1", dbstate.HITLAccepted)
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends after recovery = %d, want 1", n)
	}
}

func TestUncertainHoldFailsOnlyWhileTheAskStillWaits(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.Opts.UncertainHold = 50 * time.Millisecond })
	e.k.onSend = func(*fakeKagent, hitl.Send) error { return context.DeadlineExceeded }
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	// The ask still waits and the message never shows: the answer failed, and the owner may answer again.
	r := e.waitResponse("act-1", dbstate.HITLRejectedTransport)
	if r.Detail == nil {
		t.Fatal("no detail")
	}
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d", n)
	}
	view, err := e.svc.View(context.Background(), req.ID)
	if err != nil || !view.Answerable {
		t.Fatalf("request should be answerable again: %+v, %v", view, err)
	}
	// The request is back in the inbox, so the owner's badge gets an event for it: Respond sent 0,
	// the refusal sends 1.
	if got := e.inboxUnread(); len(got) < 2 || got[len(got)-1] != 1 || got[len(got)-2] != 0 {
		t.Fatalf("inbox:updated unread counts %v, want ... 0, 1", got)
	}
	e.k.onSend = nil
	// The same action id reads back the failed receipt and sends nothing.
	again, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1"))
	if err != nil || again.TransportState == nil || *again.TransportState != "rejected_transport" {
		t.Fatalf("repeat of the failed action: %+v, %v", again, err)
	}
	if again.Response != nil || again.TransportDetail == nil || !strings.Contains(*again.TransportDetail, "never showed") {
		t.Fatalf("a failed answer is not shown as the answer, and says why: %+v", again)
	}
	// A fresh action id sends again, because the first answer is known not to have landed.
	e.run()
	retry := approveAll("t1")
	retry.ActionId = "act-2"
	if _, err := e.svc.Respond(context.Background(), req.ID, retry); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-2", dbstate.HITLAccepted)
	if n := e.k.sendCount(); n != 2 {
		t.Fatalf("sends = %d, want 2", n)
	}
}

func TestNotSentStaysRecordedAndIsRetried(t *testing.T) {
	e := newEnv(t)
	e.k.sendErr = &kagent.Unreachable{Err: errors.New("dial")}
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := e.response("act-1").State; got != dbstate.HITLRecorded {
		t.Fatalf("state = %s, want recorded", got)
	}
	e.k.set(func() { e.k.sendErr = nil })
	e.waitResponse("act-1", dbstate.HITLAccepted)
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}
}

func TestResponseNotSentWhenTheAskMovedOn(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	// The task is answered elsewhere between the observer's last look and the dispatch.
	e.k.set(func() { e.k.tasks["task-a"].Status = a2a.TaskStatus{State: a2a.TaskStateWorking} })
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	e.run()
	r := e.waitResponse("act-1", dbstate.HITLRejectedTransport)
	if r.Detail == nil {
		t.Fatal("no detail")
	}
	if n := e.k.sendCount(); n != 0 {
		t.Fatalf("sends = %d, want 0", n)
	}
}

func TestRespondFlagOff(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.WritesEnabled = false })
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	body := approveAll("t1")
	_, err := e.api.RespondHITL(context.Background(), api.RespondHITLRequestObject{RequestId: req.ID, Body: &body})
	if apierr.StatusOf(err) != 503 {
		t.Fatalf("err = %v, want 503", err)
	}
	if n := e.count(`SELECT count(*) FROM hitl_responses`); n != 0 {
		t.Fatalf("responses = %d", n)
	}
	g, err := e.api.GetHITL(context.Background(), api.GetHITLRequestObject{RequestId: req.ID})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := g.(api.GetHITL200JSONResponse)
	if !ok || v.WritesEnabled || v.Answerable {
		t.Fatalf("view = %T %+v", g, v)
	}
}

func TestRespondValidation(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1", "t2")))
	e.k.put(waitingTask("task-b", "msg-b", askRequest("q1")))
	e.observe()
	a, b := e.requestFor("task-a"), e.requestFor("task-b")
	ctx := context.Background()

	respond := func(reqID string, in api.HITLDecisionInput) (api.RespondHITLResponseObject, int) {
		got, err := e.api.RespondHITL(ctx, api.RespondHITLRequestObject{RequestId: reqID, Body: &in})
		if err != nil {
			if _, ok := apierr.As(err); !ok {
				t.Fatal(err)
			}
			return nil, apierr.StatusOf(err)
		}
		return got, 200
	}
	tools := func(actionID string, ids ...string) api.HITLDecisionInput {
		in := approveAll(ids...)
		in.ActionId = actionID
		return in
	}
	for name, tc := range map[string]struct {
		req string
		in  api.HITLDecisionInput
	}{
		"missing a tool":         {a.ID, tools("v1", "t1")},
		"unknown tool":           {a.ID, tools("v2", "t1", "t2", "t9")},
		"duplicate tool":         {a.ID, tools("v3", "t1", "t1", "t2")},
		"empty action id":        {a.ID, tools("", "t1", "t2")},
		"answer to an approval":  {a.ID, decision("v4", answer("q1", "main"))},
		"approval to a question": {b.ID, tools("v5", "t1")},
		"wrong question id":      {b.ID, decision("v6", answer("zz", "main"))},
		"not a choice":           {b.ID, decision("v7", answer("q1", "elsewhere"))},
		"approved with reason": {a.ID, decision("v8", api.ToolApprovalResponse{
			Type: api.ToolApprovalResponseTypeToolApprovalResponse,
			Approvals: []api.ToolApproval{
				{Id: "t1", Approved: true, RejectionReason: new("no")}, {Id: "t2", Approved: true},
			},
		})},
	} {
		if _, status := respond(tc.req, tc.in); status != 422 {
			t.Errorf("%s: want 422", name)
		}
	}
	if _, status := respond("hitl_nope", tools("v9", "t1")); status != 404 {
		t.Error("unknown request: want 404")
	}
	if n := e.count(`SELECT count(*) FROM hitl_responses`); n != 0 {
		t.Fatalf("invalid answers recorded %d responses", n)
	}

	// A rejection with a reason is accepted, and its action id cannot be reused for another answer.
	ok := decision("ok-1", api.ToolApprovalResponse{
		Type: api.ToolApprovalResponseTypeToolApprovalResponse,
		Approvals: []api.ToolApproval{
			{Id: "t1", Approved: false, RejectionReason: new("too risky")}, {Id: "t2", Approved: true},
		},
	})
	resp, _ := respond(a.ID, ok)
	got, ok2 := resp.(api.RespondHITL200JSONResponse)
	if !ok2 {
		t.Fatal("valid answer: want 200")
	}
	calls := got.Response.Calls
	if len(calls) != 2 || *calls[0].Approved || !*calls[1].Approved || calls[0].ArgumentsHash == "" {
		t.Fatalf("calls = %+v", calls)
	}
	if _, status := respond(a.ID, tools("ok-1", "t1", "t2")); status != 409 {
		t.Error("action id reused for a different answer: want 409")
	}
	if _, status := respond(b.ID, decision("ok-1", answer("q1", "main"))); status != 409 {
		t.Error("action id reused on another request: want 409")
	}
	if _, status := respond(a.ID, tools("ok-2", "t1", "t2")); status != 409 {
		t.Error("second answer to a request that has one: want 409")
	}
	// A request that is no longer pending cannot be answered.
	e.k.set(func() { e.k.tasks["task-b"].Status = a2a.TaskStatus{State: a2a.TaskStateWorking} })
	e.observe()
	if _, status := respond(b.ID, decision("ok-3", answer("q1", "main"))); status != 409 {
		t.Error("unavailable request: want 409")
	}
}

func TestObserverOutageKeepsCheckpoints(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.Opts.PageSize, s.Opts.PagesPerScan = 1, 1 })
	for i := range 3 {
		e.k.put(waitingTask(fmt.Sprintf("task-%d", i), fmt.Sprintf("msg-%d", i), askRequest(fmt.Sprintf("q%d", i))))
	}
	e.observe() // page 1 of 3
	if n := len(e.requests()); n != 1 {
		t.Fatalf("requests after first page = %d, want 1", n)
	}
	cursor := func() string {
		var c *string
		if err := e.pool.QueryRow(context.Background(), `SELECT task_cursor FROM hitl_sessions WHERE kagent_session_id = $1`, ksid).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return deref(c)
	}
	if got := cursor(); got != "1" {
		t.Fatalf("cursor = %q, want 1", got)
	}

	e.k.set(func() { e.k.listErr = &kagent.Unreachable{Err: errors.New("down")}; e.k.getErr = e.k.listErr })
	e.observe()
	e.observe()
	if got := cursor(); got != "1" {
		t.Fatalf("cursor after outage = %q, want 1", got)
	}
	if n := len(e.requests()); n != 1 {
		t.Fatalf("requests after outage = %d, want 1", n)
	}
	st, err := e.svc.Status(context.Background())
	if err != nil || len(st.Diagnostics) == 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if r := e.requestFor("task-0"); r.Availability != dbstate.HITLPending {
		t.Fatalf("availability during a short outage = %s", r.Availability)
	}

	e.k.set(func() { e.k.listErr, e.k.getErr = nil, nil })
	e.observe()
	e.observe()
	if n := len(e.requests()); n != 3 {
		t.Fatalf("requests after recovery = %d, want 3", n)
	}
}

func TestStaleReopenAndUnavailable(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.Opts.StaleAfter = 30 * time.Millisecond })
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.k.put(waitingTask("task-b", "msg-b", askRequest("q1")))
	e.observe()
	a, b := e.requestFor("task-a"), e.requestFor("task-b")

	e.k.set(func() { e.k.listErr = &kagent.Unreachable{Err: errors.New("down")}; e.k.getErr = e.k.listErr })
	time.Sleep(60 * time.Millisecond)
	e.observe()
	if got := e.requestFor("task-a").Availability; got != dbstate.HITLStale {
		t.Fatalf("availability after a long outage = %s, want stale", got)
	}
	v, err := e.svc.View(context.Background(), a.ID)
	if err != nil || v.Answerable || v.Request.Availability != api.HITLProjectionAvailabilityStale || v.UnavailableReason == nil {
		t.Fatalf("stale view = %+v, %v", v, err)
	}
	if _, err := e.svc.Respond(context.Background(), a.ID, approveAll("t1")); !errors.Is(err, hitl.ErrConflict) {
		t.Fatalf("answering a stale request: %v", err)
	}

	// kagent is back: the stale request reopens, and the other task has moved on.
	e.k.set(func() {
		e.k.listErr, e.k.getErr = nil, nil
		e.k.tasks["task-b"].Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
	})
	e.observe()
	if got := e.requestFor("task-a").Availability; got != dbstate.HITLPending {
		t.Fatalf("availability after recovery = %s, want pending", got)
	}
	rb := e.requestFor("task-b")
	if rb.ID != b.ID || rb.Availability != dbstate.HITLUnavailable || rb.UnavailableReason == nil {
		t.Fatalf("moved-on request = %+v", rb)
	}
	if n := e.count(`SELECT count(*) FROM attention_items WHERE state = 'open'`); n != 1 {
		t.Fatalf("open attention rows = %d, want 1", n)
	}

	// The task disappears from kagent.
	e.k.set(func() { delete(e.k.tasks, "task-a") })
	e.observe()
	if got := e.requestFor("task-a").Availability; got != dbstate.HITLUnavailable {
		t.Fatalf("availability of a deleted task = %s", got)
	}
}

func TestNewerAskSupersedesOlder(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-1", toolRequest("t1")))
	e.observe()
	old := e.requestFor("task-a")

	e.k.set(func() { e.k.tasks["task-a"] = waitingTask("task-a", "msg-2", toolRequest("t1", "t2")) })
	e.observe()

	reqs := e.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	var pending, gone int
	for _, r := range reqs {
		switch r.Availability {
		case dbstate.HITLPending:
			pending++
			if r.ID == old.ID {
				t.Fatal("the old request is still pending")
			}
		case dbstate.HITLUnavailable:
			gone++
		}
	}
	if pending != 1 || gone != 1 {
		t.Fatalf("pending %d, unavailable %d", pending, gone)
	}
	if n := e.count(`SELECT count(*) FROM attention_items WHERE state = 'open'`); n != 1 {
		t.Fatalf("open attention rows = %d, want 1", n)
	}
}

func TestMalformedAskIsADiagnosticOnly(t *testing.T) {
	e := newEnv(t)
	bad := toolRequest("t1")
	bad["tools"] = []any{}
	e.k.put(waitingTask("task-a", "msg-a", bad))
	e.observe()
	if n := len(e.requests()); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
	st, err := e.svc.Status(context.Background())
	if err != nil || len(st.Diagnostics) != 1 {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestAMessageInAnotherTaskIsNotAnAcceptedAnswer(t *testing.T) {
	e := newEnv(t)
	e.k.onSend = func(*fakeKagent, hitl.Send) error { return context.DeadlineExceeded }
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-1", dbstate.HITLUncertain)
	// While the ask still waits, a recheck reads only that task; it never lists the conversation.
	e.k.set(func() { e.k.finds = 0 })
	time.Sleep(100 * time.Millisecond)
	if n := e.k.findCount(); n != 0 {
		t.Fatalf("lookup listed the conversation %d times while the ask waited", n)
	}
	// kagent took the message into a new task and the old one moved on.
	e.k.set(func() {
		e.k.tasks["task-a"].Status = a2a.TaskStatus{State: a2a.TaskStateCanceled}
		e.k.tasks["task-z"] = &a2a.Task{
			ID: "task-z", ContextID: ksid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
			History: []*a2a.Message{userMessage(e.k.sends[0])},
		}
	})
	r := e.waitResponse("act-1", dbstate.HITLRejectedTransport)
	if !strings.Contains(deref(r.Detail), "new turn") {
		t.Fatalf("detail = %q, want the new-turn reason", deref(r.Detail))
	}
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}
	view, err := e.svc.View(context.Background(), req.ID)
	if err != nil || view.Response != nil || view.TransportDetail == nil || !strings.Contains(*view.TransportDetail, "new turn") {
		t.Fatalf("view = %+v, %v", view, err)
	}
}

func TestAMessageWithAnotherAnswerIsRejected(t *testing.T) {
	e := newEnv(t)
	e.k.onSend = func(f *fakeKagent, s hitl.Send) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		other := userMessage(s)
		other.Metadata = map[string]any{kagent.HITLExtension: map[string]any{"type": "tool_approval_response", "approvals": []any{}}}
		task := f.tasks[s.TaskID]
		task.History = append(task.History, other)
		task.Status = a2a.TaskStatus{State: a2a.TaskStateWorking}
		return nil
	}
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	r := e.waitResponse("act-1", dbstate.HITLRejectedTransport)
	if !strings.Contains(deref(r.Detail), "different answer") {
		t.Fatalf("detail = %q", deref(r.Detail))
	}
}

func TestAMovedOnTaskFailsTheAnswerOnlyAfterTheHold(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) {
		s.Opts.UncertainHold = 300 * time.Millisecond
		s.Opts.UncertainCeiling = 100 * time.Millisecond
	})
	e.k.onSend = func(*fakeKagent, hitl.Send) error { return context.DeadlineExceeded }
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-1", dbstate.HITLUncertain)
	// The task moved on and no task shows the message. Until the hold ends the answer may still turn up.
	e.k.set(func() { e.k.tasks["task-a"].Status = a2a.TaskStatus{State: a2a.TaskStateCanceled} })
	time.Sleep(100 * time.Millisecond)
	if got := e.response("act-1").State; got != dbstate.HITLUncertain {
		t.Fatalf("state before the hold ended = %s, want uncertain", got)
	}
	r := e.waitResponse("act-1", dbstate.HITLRejectedTransport)
	if !strings.Contains(deref(r.Detail), "moved on") {
		t.Fatalf("detail = %q", deref(r.Detail))
	}
	if n := e.k.sendCount(); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}
}

func TestUncertainRechecksBackOff(t *testing.T) {
	e := newEnv(t)
	e.k.onSend = func(*fakeKagent, hitl.Send) error { return context.DeadlineExceeded }
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	e.run()
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-1", dbstate.HITLUncertain)
	before := e.k.getCount()
	time.Sleep(400 * time.Millisecond)
	// 20 ms, 40 ms, 80 ms, 160 ms: a flat 20 ms would read about twenty times.
	if n := e.k.getCount() - before; n > 8 {
		t.Fatalf("%d lookups in 400 ms; the recheck delay does not grow", n)
	}
	if n := e.count(`SELECT rechecks FROM hitl_responses WHERE id = 'act-1'`); n < 2 {
		t.Fatalf("rechecks = %d, want at least 2", n)
	}
}

func (f *fakeKagent) findCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.finds
}

// clone copies a task so a reader never shares memory with the test's later edits.
func clone(t *a2a.Task) *a2a.Task {
	c := *t
	c.History = slices.Clone(t.History)
	return &c
}

// addSession binds another Mainloop session to its own kagent session.
func (e *env) addSession(id, kagentSession, role string) {
	e.t.Helper()
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx,
		`INSERT INTO sessions (id, user_id, title, description, prompt) VALUES ($1, $2, 'Other', 'd', 'p')`, id, owner); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx,
		`INSERT INTO agent_bindings (session_id, kind, role, kagent_session_id) VALUES ($1, 'claude', $2, $3)`,
		id, role, kagentSession); err != nil {
		e.t.Fatal(err)
	}
}

func inContext(t *a2a.Task, contextID string) *a2a.Task {
	t.ContextID = contextID
	return t
}

func TestAWorkspaceSessionIsAskedOnItsOwnAgent(t *testing.T) {
	wsAgent := kagent.AgentRef{Namespace: "kagent", Name: "claude-ws"}
	e := newEnv(t, func(s *hitl.Service) {
		s.Agents = &sessions.Service{Agent: agent}
	})
	// The only session is workspace-bound, and kagent refuses any Agent but the workspace's.
	ctx := context.Background()
	for _, q := range []string{
		`DELETE FROM agent_bindings`,
		`DELETE FROM sessions`,
	} {
		if _, err := e.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	e.addSession("sess-ws", "ks-ws", "agent")
	for _, q := range []string{
		`INSERT INTO projects (id, user_id, owner, name, full_name, html_url) VALUES ('p', $1, 'o', 'n', 'o/n', 'https://x')`,
		`INSERT INTO workspaces (id, user_id, project_id, repo_url, branch, agent_kind, agent_namespace, agent_name, request_id)
		 VALUES ('sess-ws', $1, 'p', 'https://x', 'b', 'claude', 'kagent', 'claude-ws', 'req-ws')`,
	} {
		if _, err := e.pool.Exec(ctx, q, owner); err != nil {
			t.Fatal(err)
		}
	}
	e.k.set(func() { e.k.wantAgent = &wsAgent })
	e.k.put(inContext(waitingTask("task-a", "msg-a", toolRequest("t1")), "ks-ws"))

	e.observe()
	req := e.requestFor("task-a")
	if req.AgentNamespace != wsAgent.Namespace || req.AgentName != wsAgent.Name {
		t.Fatalf("request agent = %s/%s, want the workspace's %s", req.AgentNamespace, req.AgentName, wsAgent.Name)
	}
	var hsAgent string
	if err := e.pool.QueryRow(ctx, `SELECT agent_name FROM hitl_sessions WHERE kagent_session_id = 'ks-ws'`).Scan(&hsAgent); err != nil || hsAgent != wsAgent.Name {
		t.Fatalf("hitl_sessions agent = %q, %v", hsAgent, err)
	}
	e.run()
	if _, err := e.svc.Respond(ctx, req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	e.waitResponse("act-1", dbstate.HITLAccepted)
}

func TestAMainSessionUsesTheMainAgent(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) {
		s.Agents = &sessions.Service{Agent: agent}
	})
	e.k.set(func() { e.k.wantAgent = &agent })
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	if got := e.requestFor("task-a").AgentName; got != agent.Name {
		t.Fatalf("agent = %q", got)
	}
}

func TestAUnresolvableSessionIsReportedAndSkipped(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.Agents = &sessions.Service{Agent: agent} })
	e.addSession("sess-2", "ks-2", "agent") // no workspace and no provider registry
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	if n := e.count(`SELECT count(*) FROM hitl_sessions`); n != 1 {
		t.Fatalf("hitl_sessions = %d, want only the resolvable one", n)
	}
	st, err := e.svc.Status(context.Background())
	if err != nil || len(st.Diagnostics) == 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestAPoisonedSessionDoesNotStarveTheObserver(t *testing.T) {
	for name, poison := range map[string]error{
		"config":          &kagent.ConfigError{Msg: "kagent control service configuration failure (A2A auth refusal)"},
		"outcome unknown": &kagent.OutcomeUnknown{Op: "A2A tasks/list", Detail: "reply unreadable"},
		"deadline":        context.DeadlineExceeded,
		"protocol":        &kagent.ProtocolError{Op: "A2A tasks/list", Status: 500},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, func(s *hitl.Service) {
				s.Opts.StaleAfter = 30 * time.Millisecond
				s.Opts.ScanBackoff, s.Opts.ScanBackoffCeiling = time.Hour, time.Hour
			})
			e.addSession("sess-2", "ks-2", "agent")
			e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
			e.k.put(inContext(waitingTask("task-b", "msg-b", askRequest("q1")), "ks-2"))
			e.observe()
			if n := len(e.requests()); n != 2 {
				t.Fatalf("requests = %d, want 2", n)
			}

			// ks-1 now fails to list, and ks-2's task moves on while a new one appears there.
			e.k.set(func() {
				e.k.listErrFor = map[string]error{ksid: poison}
				e.k.tasks["task-b"].Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
				e.k.tasks["task-c"] = inContext(waitingTask("task-c", "msg-c", askRequest("q2")), "ks-2")
			})
			time.Sleep(60 * time.Millisecond) // longer than StaleAfter
			e.observe()
			if got := e.requestFor("task-c"); got.Availability != dbstate.HITLPending {
				t.Fatalf("the healthy session was not scanned: %+v", got)
			}
			if got := e.requestFor("task-b").Availability; got != dbstate.HITLUnavailable {
				t.Fatalf("the refresh loop did not run: task-b is %s", got)
			}
			// The failing session's own request is confirmed by its own read, so it is not stale.
			if got := e.requestFor("task-a").Availability; got != dbstate.HITLPending {
				t.Fatalf("a scan failure made a readable request %s", got)
			}
			var failures int
			var next *time.Time
			if err := e.pool.QueryRow(context.Background(),
				`SELECT failures, next_scan_at FROM hitl_sessions WHERE kagent_session_id = $1`, ksid).Scan(&failures, &next); err != nil {
				t.Fatal(err)
			}
			if failures != 1 || next == nil || !next.After(time.Now().Add(30*time.Minute)) {
				t.Fatalf("failures %d, next scan %v; the session should be backed off", failures, next)
			}
			st, err := e.svc.Status(context.Background())
			if err != nil || !slices.ContainsFunc(st.Diagnostics, func(d api.HITLObserverDiagnostic) bool { return d.RuntimeSessionId == ksid }) {
				t.Fatalf("no diagnostic for the failing session: %+v, %v", st, err)
			}

			// The backed-off session is left alone; the other one is still read.
			before, beforeOther := e.k.listed(ksid), e.k.listed("ks-2")
			e.observe()
			if e.k.listed(ksid) != before || e.k.listed("ks-2") == beforeOther {
				t.Fatalf("listed ks-1 %d→%d, ks-2 %d→%d", before, e.k.listed(ksid), beforeOther, e.k.listed("ks-2"))
			}
		})
	}
}

func TestASessionComesBackAfterItsBackoff(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) {
		s.Opts.ScanBackoff, s.Opts.ScanBackoffCeiling = 20*time.Millisecond, 20*time.Millisecond
	})
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.k.set(func() { e.k.listErrFor = map[string]error{ksid: &kagent.ConfigError{Msg: "refused"}} })
	e.observe()
	if n := len(e.requests()); n != 0 {
		t.Fatalf("requests = %d", n)
	}
	e.k.set(func() { e.k.listErrFor = nil })
	time.Sleep(40 * time.Millisecond)
	e.observe()
	if n := len(e.requests()); n != 1 {
		t.Fatalf("requests after the backoff = %d, want 1", n)
	}
	if n := e.count(`SELECT failures FROM hitl_sessions WHERE kagent_session_id = 'ks-1'`); n != 0 {
		t.Fatalf("failures after a good scan = %d", n)
	}
}

func TestAnUnreachableKagentEndsTheScanButStalenessComesFromRefresh(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) { s.Opts.StaleAfter = 30 * time.Millisecond })
	e.addSession("sess-2", "ks-2", "agent")
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	e.k.set(func() {
		e.k.listErr = &kagent.Unreachable{Err: errors.New("down")}
		e.k.getErr = e.k.listErr
	})
	time.Sleep(60 * time.Millisecond)
	e.observe()
	if got := e.requestFor("task-a").Availability; got != dbstate.HITLStale {
		t.Fatalf("availability = %s, want stale (its own read failed)", got)
	}
	// Unreachable is not the session's fault: nobody is backed off.
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE failures > 0`); n != 0 {
		t.Fatalf("%d sessions backed off by an outage", n)
	}
}

func TestANestedRequestIsShownButNotAnswerable(t *testing.T) {
	e := newEnv(t)
	req := toolRequest("t1")
	req["nested"] = map[string]any{
		"task_id": "sub-task", "context_id": "sub-ctx", "subagent_name": "helper",
		"tools": []any{map[string]any{"id": "n1", "call_id": "call-n1", "name": "run_n1", "args": map[string]any{}}},
	}
	e.k.put(waitingTask("task-a", "msg-a", req))
	e.observe()
	r := e.requestFor("task-a")
	view, err := e.svc.View(context.Background(), r.ID)
	if err != nil || view.Answerable || view.UnavailableReason == nil {
		t.Fatalf("view = %+v, %v", view, err)
	}
	// Every form of answer gets the same refusal, whether or not it fits the request.
	for name, in := range map[string]api.HITLDecisionInput{
		"approves the top-level tool": approveAll("t1"),
		"approves the nested tool":    approveAll("n1"),
		"approves nothing it asks":    approveAll("nope"),
		"answers a question":          decision("act-2", answer("q1", "main")),
	} {
		_, err = e.svc.Respond(context.Background(), r.ID, in)
		if !errors.Is(err, hitl.ErrConflict) || !strings.Contains(err.Error(), "delegated agent") {
			t.Fatalf("%s: respond err = %v, want the nested conflict", name, err)
		}
	}
	if n := e.count(`SELECT count(*) FROM hitl_responses`); n != 0 {
		t.Fatalf("responses = %d", n)
	}
}

func TestActionIDMayBe2048Characters(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	r := e.requestFor("task-a")
	long := approveAll("t1")
	long.ActionId = strings.Repeat("a", 2049)
	if _, err := e.svc.Respond(context.Background(), r.ID, long); !errors.Is(err, hitl.ErrInvalid) {
		t.Fatalf("2049 characters: err = %v, want invalid", err)
	}
	long.ActionId = strings.Repeat("a", 2048)
	if _, err := e.svc.Respond(context.Background(), r.ID, long); err != nil {
		t.Fatalf("2048 characters: %v", err)
	}
}

func TestAReplacedBindingDropsItsObserverRow(t *testing.T) {
	e := newEnv(t)
	e.observe()
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = 'ks-1'`); n != 1 {
		t.Fatalf("hitl_sessions = %d", n)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE agent_bindings SET kagent_session_id = 'ks-new' WHERE session_id = $1`, session); err != nil {
		t.Fatal(err)
	}
	e.observe()
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = 'ks-1'`); n != 0 {
		t.Fatalf("the old observer row survived: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = 'ks-new'`); n != 1 {
		t.Fatalf("the new observer row is missing: %d", n)
	}
}

func TestInboxUnreadCountCountsUnread(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.k.put(waitingTask("task-b", "msg-b", askRequest("q1")))
	e.observe()
	if _, err := e.pool.Exec(context.Background(), `UPDATE attention_items SET read_at = now() WHERE task_id = 'task-a'`); err != nil {
		t.Fatal(err)
	}
	e.k.put(waitingTask("task-c", "msg-c", askRequest("q2")))
	e.observe()
	var n int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT (payload->>'unread_count')::int FROM events WHERE type = 'inbox:updated' ORDER BY id DESC LIMIT 1`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("unread_count = %d, %v; three are open and one is read", n, err)
	}
}

// The owner's answer takes the request out of the inbox, so the same transaction that records it
// publishes inbox:updated with the new unread count.
func TestRespondPublishesTheInboxEventWithTheAnswer(t *testing.T) {
	e := newEnv(t)
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.observe()
	req := e.requestFor("task-a")
	inbox := func() []string {
		rows, err := e.pool.Query(context.Background(), `SELECT payload::text FROM events WHERE type = 'inbox:updated' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		return out
	}
	before := len(inbox())
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	evs := inbox()
	if len(evs) != before+1 || !strings.Contains(evs[len(evs)-1], `"unread_count": 0`) {
		t.Fatalf("events %v", evs)
	}
	// The same action again records nothing and publishes nothing.
	if _, err := e.svc.Respond(context.Background(), req.ID, approveAll("t1")); err != nil {
		t.Fatal(err)
	}
	if n := len(inbox()); n != before+1 {
		t.Fatalf("a repeat published: %d events", n)
	}
}

// kagent no longer has the conversation while its Agent is still there: the session is given up at
// once instead of failing every scan, and its live request is closed.
func TestAConversationKagentNoLongerHasIsNoLongerScanned(t *testing.T) {
	e := newEnv(t, func(s *hitl.Service) {
		s.Opts.ScanBackoff, s.Opts.ScanBackoffCeiling = time.Millisecond, time.Millisecond
	})
	e.addSession("sess-2", "ks-2", "agent")
	e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
	e.k.put(inContext(waitingTask("task-b", "msg-b", askRequest("q1")), "ks-2"))
	e.observe()
	e.k.set(func() { e.k.listErrFor = map[string]error{ksid: &kagent.TaskNotFound{}} })

	e.observe()

	got := e.requestFor("task-a")
	if got.Availability != dbstate.HITLUnavailable || got.UnavailableReason == nil ||
		*got.UnavailableReason != "kagent no longer has this conversation" {
		t.Fatalf("the gone conversation's request is %s (%v), want unavailable", got.Availability, got.UnavailableReason)
	}
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = $1 AND gone_at IS NOT NULL AND failures = 0`, ksid); n != 1 {
		t.Fatalf("the session is not marked gone without a backoff")
	}
	if got := e.requestFor("task-b").Availability; got != dbstate.HITLPending {
		t.Fatalf("the other session's request is %s", got)
	}
	before, beforeOther := e.k.listed(ksid), e.k.listed("ks-2")
	e.observe()
	if e.k.listed(ksid) != before || e.k.listed("ks-2") == beforeOther {
		t.Fatalf("listed the gone session %d→%d, the other %d→%d", before, e.k.listed(ksid), beforeOther, e.k.listed("ks-2"))
	}
	if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = $1`, ksid); n != 1 {
		t.Fatalf("the gone session's row was dropped, so it would be adopted again")
	}
}

// kagent says not found for a missing Agent too, so a session is kept, and backed off, while the
// Agent is missing or cannot be read.
func TestANotFoundWithoutTheAgentKeepsTheBackoff(t *testing.T) {
	for name, set := range map[string]func(f *fakeKagent){
		"agent missing":    func(f *fakeKagent) { f.missingAgent = true },
		"agent unreadable": func(f *fakeKagent) { f.agentErr = &kagent.Unreachable{Err: context.DeadlineExceeded} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, func(s *hitl.Service) {
				s.Opts.ScanBackoff, s.Opts.ScanBackoffCeiling = time.Hour, time.Hour
			})
			e.k.put(waitingTask("task-a", "msg-a", toolRequest("t1")))
			e.observe()
			e.k.set(func() {
				e.k.listErrFor = map[string]error{ksid: &kagent.TaskNotFound{}}
				set(e.k)
			})

			e.observe()

			if n := e.count(`SELECT count(*) FROM hitl_sessions WHERE kagent_session_id = $1 AND gone_at IS NULL AND failures = 1`, ksid); n != 1 {
				t.Fatalf("the session was not kept and backed off")
			}
			if got := e.requestFor("task-a").Availability; got != dbstate.HITLPending {
				t.Fatalf("the request is %s, want pending", got)
			}
			if e.k.agentChecks != 1 {
				t.Fatalf("agent checks = %d, want 1", e.k.agentChecks)
			}
		})
	}
}
