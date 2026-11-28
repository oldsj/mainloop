package sessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/agentcontext"
	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/events"
	"github.com/oldsj/mainloop/server/internal/hitl"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/progress"
	"github.com/oldsj/mainloop/server/internal/projectcontext"
	"github.com/oldsj/mainloop/server/internal/reconcile"
	kagentapi "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

const (
	userRole      = api.MessageRoleUser
	assistantRole = api.MessageRoleAssistant

	// createAttempts is how many times a delivery tries to create the kagent session before it is
	// failed as not sent. Creating is idempotent by request id, so each try is safe.
	createAttempts = 5
	createBackoff  = 2 * time.Second
	createBackoffM = time.Minute
)

// NotSentPrefix starts the detail of a delivery that ended before kagent took the message. It was
// never sent, so sending the same text again cannot deliver it twice: tasks resends a report on
// such a failure for longer than on one whose fate is unknown.
const NotSentPrefix = "not sent: "

// NotSent reports whether a delivery's detail says its message was never sent.
func NotSent(detail *string) bool { return detail != nil && strings.HasPrefix(*detail, NotSentPrefix) }

// assistantNS derives the id of a mirrored reply, so mirroring one twice is a no-op.
var assistantNS = uuid.MustParse("6a2f6f0e-3a54-4c3c-9f0a-8b0d1b8f4e51")

func assistantID(sessionID string, taskID a2a.TaskID) string {
	return uuid.NewSHA1(assistantNS, []byte("assistant:"+sessionID+":"+string(taskID))).String()
}

// Table is the delivery ledger as an intent table.
func Table() reconcile.Table {
	return reconcile.NewTable("deliveries",
		string(dbstate.DeliveryRecorded), string(dbstate.DeliverySending),
		string(dbstate.DeliveryDelivered), string(dbstate.DeliveryUncertain))
}

// DeliveryLoop sends recorded messages, follows their tasks to the end and settles uncertain
// sends by lookup. A handler follows a whole turn, so the loop runs many at once.
func (s *Service) DeliveryLoop() reconcile.Loop {
	o := s.opts()
	return reconcile.Loop{
		Name: "deliveries", Table: Table(), Handle: s.handle,
		Concurrency: o.Concurrency, Lease: o.Lease, Wake: []string{DeliveryChannel},
	}
}

// EnsureSweep makes sure the main session exists, so the first GET /main-thread after a fresh
// install already shows it.
func (s *Service) EnsureSweep() reconcile.Sweep {
	return reconcile.Sweep{
		Name: "ensure-main-session", Every: s.opts().EnsureEvery,
		Run: func(ctx context.Context) error {
			_, err := s.EnsureMain(ctx)
			return err
		},
	}
}

// strandedQueueBatch bounds how many sessions one pass of [Service.PromoteStrandedQueuedSweep]
// looks at.
const strandedQueueBatch = 50

// PromoteStrandedQueuedSweep promotes a queued delivery that nothing blocks any more. The normal
// path releases a session's own backlog as it goes, under mainloop:send:<session>, whenever a send
// is admitted or a turn ends or goes past its uncertainty hold; this sweep is the recovery path for
// the rare case that left a queued row behind with nothing left to release it (a crash between the
// admission decision and the promotion, or an old write from before this coordination existed).
func (s *Service) PromoteStrandedQueuedSweep() reconcile.Sweep {
	return reconcile.Sweep{Name: "promote-stranded-queued", Every: 30 * time.Second, Run: s.PromoteStrandedQueued}
}

// PromoteStrandedQueued runs one pass of [Service.PromoteStrandedQueuedSweep].
func (s *Service) PromoteStrandedQueued(ctx context.Context) error {
	hold := s.opts().UncertainHold.Seconds()
	ids, err := dbq.New(s.Pool).ListStrandedQueuedSessions(ctx, dbq.ListStrandedQueuedSessionsParams{
		HoldSeconds: hold, LimitCount: strandedQueueBatch,
	})
	if err != nil {
		return fmt.Errorf("list stranded queued sessions: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := s.promoteStrandedQueued(ctx, id, hold); err != nil {
			s.log().WarnContext(ctx, "could not promote a stranded queued delivery", "session_id", id, "error", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// promoteStrandedQueued releases the oldest queued delivery of sessionID, under the same lock and
// the same blocking predicate as a send or a settle, so it never races either.
func (s *Service) promoteStrandedQueued(ctx context.Context, sessionID string, hold float64) error {
	return events.InTxPublish(ctx, s.Pool, func(tx pgx.Tx) ([]events.Draft, error) {
		if err := db.XactLock(ctx, tx, "mainloop:send:"+sessionID); err != nil {
			return nil, err
		}
		q := dbq.New(tx)
		promoted, err := promoteNextQueued(ctx, q, sessionID, hold)
		if err != nil {
			return nil, err
		}
		if promoted != "" {
			if err := q.RefreshSessionStatus(ctx, sessionID); err != nil {
				return nil, fmt.Errorf("refresh session status: %w", err)
			}
			if err := q.NotifyEvent(ctx, dbq.NotifyEventParams{Channel: DeliveryChannel, Payload: promoted}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
}

// turn is one claimed delivery.
type turn struct {
	s   *Service
	c   reconcile.Claim
	d   dbq.GetDeliveryContextRow
	cur dbstate.DeliveryState
	// agent is the kagent Agent that runs the session.
	agent kagent.AgentRef
	// ksid is the kagent session, once known.
	ksid string
	// taskID is the task of this message, once known.
	taskID string
	// uncertainSince is when the delivery became uncertain.
	uncertainSince time.Time
	// act is what the task has been seen doing, for the stall watch (stall.go).
	act activity
}

func (s *Service) handle(ctx context.Context, c reconcile.Claim) (reconcile.Outcome, error) {
	d, err := dbq.New(s.Pool).GetDeliveryContext(ctx, c.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The session was deleted; nothing is owed. A turn still shown for it would never end otherwise.
		s.Progress.EndMessage(c.ID)
		return reconcile.Recorded(), nil
	}
	if err != nil {
		return reconcile.Retry(), fmt.Errorf("load delivery: %w", err)
	}
	t := &turn{s: s, c: c, d: d, cur: d.State, uncertainSince: d.UpdatedAt}
	if d.ActivityKind != nil {
		t.act.kind = dbstate.ActivityKind(*d.ActivityKind)
	}
	t.act.stalled = d.StalledAt != nil
	t.act.at = d.UpdatedAt
	if d.ActivityAt != nil {
		t.act.at = *d.ActivityAt
	}
	if d.TaskID != nil {
		t.taskID = *d.TaskID
	}
	if d.KagentSessionID != nil {
		t.ksid = *d.KagentSessionID
	}
	if d.SentKagentSessionID != nil && c.State != string(dbstate.DeliveryRecorded) {
		// Once sent, the message is looked up in the Session it was sent to, not in whatever the
		// binding names by now.
		t.ksid = *d.SentKagentSessionID
	}
	var out reconcile.Outcome
	if d.BindingSessionID != nil {
		var aerr error
		if t.agent, aerr = s.agentFor(d); aerr != nil {
			if c.State == string(dbstate.DeliveryRecorded) {
				return t.settle(ctx, dbstate.DeliveryFailed, NotSentPrefix+aerr.Error(), nil, false)
			}
			// A row past recorded may hold a running task, so it is not failed here; the log says it is
			// stuck, at error level once it has been for longer than the uncertain hold.
			lvl := slog.LevelWarn
			if time.Since(d.CreatedAt) > s.opts().UncertainHold {
				lvl = slog.LevelError
			}
			s.log().Log(ctx, lvl, "delivery is stuck: its agent cannot be resolved",
				"message_id", c.ID, "state", c.State, "age", time.Since(d.CreatedAt).Round(time.Second), "error", aerr)
			return reconcile.RetryAfter(s.opts().UncertainRecheck), nil
		}
	}
	switch {
	case d.BindingSessionID == nil:
		// The binding is gone, so nothing can be sent or followed. Fail the row; leaving it would
		// have it claimed again every lease.
		out, err = t.settle(ctx, dbstate.DeliveryFailed, "the session has no agent binding", nil, false)
	case c.State == string(dbstate.DeliveryRecorded):
		out, err = t.send(ctx)
	default:
		out, err = t.observe(ctx)
	}
	if errors.Is(err, reconcile.ErrLeaseLost) {
		s.log().WarnContext(ctx, "delivery lease lost", "message_id", c.ID, "error", err)
		return reconcile.Recorded(), nil
	}
	return out, err
}

// agentFor uses the explicit Agent selected by the query (binding first, then workspace), else
// the configured main Agent or the provider profile's Agent for the binding's kind and role.
func (s *Service) agentFor(d dbq.GetDeliveryContextRow) (kagent.AgentRef, error) {
	return s.ResolveAgent(&d.ResolvedAgentNamespace, &d.ResolvedAgentName, d.BindingKind, dbstate.BindingRole(d.BindingRole))
}

// ResolveAgent uses the explicit reference first: queries prefer a binding's stored Agent to its
// workspace's Agent. Otherwise it uses the configured main Agent for the main role or the provider
// profile's Agent for the binding's kind and role. kagent scopes a conversation to the Agent that
// owns it, so anything that talks to a session's tasks must ask this Agent.
func (s *Service) ResolveAgent(agentNamespace, agentName, kind *string, role dbstate.BindingRole) (kagent.AgentRef, error) {
	if agentNamespace != nil && agentName != nil && *agentNamespace != "" && *agentName != "" {
		return kagent.AgentRef{Namespace: *agentNamespace, Name: *agentName}, nil
	}
	return s.bindingAgent(kind, role)
}

// bindingAgent is the Agent for a binding that has no workspace.
func (s *Service) bindingAgent(kind *string, role dbstate.BindingRole) (kagent.AgentRef, error) {
	if role == dbstate.RoleMain {
		if kind == nil || *kind == ProviderClaude {
			return s.Agent, nil
		}
		return s.mainAgent(*kind)
	}
	if s.Providers == nil || kind == nil {
		return kagent.AgentRef{}, errors.New("no provider is configured for this session")
	}
	p, err := s.Providers.Resolve(*kind, string(role), false)
	if err != nil {
		return kagent.AgentRef{}, err
	}
	ref := p.Agents[string(role)]
	return kagent.AgentRef{Namespace: ref.Namespace, Name: ref.Name}, nil
}

func (t *turn) fence() (id string, owner *string, attempts int32) {
	return t.c.ID, &t.c.Owner, int32(t.c.Attempts) //nolint:gosec // attempts is a small counter
}

func lost(n int64, err error) error {
	if err != nil {
		return err
	}
	if n == 0 {
		return reconcile.ErrLeaseLost
	}
	return nil
}

// ensureKagentSession returns the binding's kagent Session, ready for a turn. It is created on
// first use and resumed if suspended, and a Session that is still starting is waited for (bounded).
// A Session kagent no longer has (its idle TTL, or deleted out of band) is replaced once, under a
// new create request id. Every step is idempotent, so repeating it after a crash is safe, and none
// holds a database lock across a kagent call.
func (t *turn) ensureKagentSession(ctx context.Context) (string, error) {
	if err := t.checkSendFence(ctx); err != nil {
		return "", err
	}
	if t.d.WorkspaceID != nil {
		// A workspace's Session belongs to the workspace service: it makes it, and wakes it. Wait for
		// an open suspend and resume the workspace first, so the send finds a ready Session.
		if t.ksid == "" {
			return "", errWorkspaceNotReady
		}
		if err := t.workspacePrepared(ctx); err != nil {
			return "", err
		}
		if t.s.Waker != nil {
			if err := t.s.Waker.Wake(ctx, *t.d.WorkspaceID); err != nil {
				return "", fmt.Errorf("wake the workspace: %w", err)
			}
		}
	}
	if t.ksid != "" && t.d.WorkspaceID == nil && dbstate.BindingRole(t.d.BindingRole) != dbstate.RoleMain {
		// A task's Session outlives its attempt's credential: a finished task's revoke deleted it,
		// and a follow-up reopens the attempt on the same Session. Issue is idempotent, so this is a
		// read when the credential is published, and republishes it under the same Secret name (which
		// the Session's credential reference names) when it was revoked.
		if _, err := t.mcpCredentials(ctx); err != nil {
			return "", err
		}
	}
	for replaced := false; ; replaced = true {
		if err := t.checkSendFence(ctx); err != nil {
			return "", err
		}
		var sess *kagentapi.Session
		var err error
		if t.ksid == "" {
			sess, err = t.createKagentSession(ctx)
		} else {
			sess, err = t.s.Kagent.GetSession(ctx, t.ksid)
		}
		var se *kagent.SessionError
		// An unbound create that kagent refuses as AlreadyExists replays a request id whose landed
		// Session was made for another Agent (a config change since the lost reply). Treat it like a
		// deleted one: replace the request id and create on the configured Agent; the orphan sweep
		// reclaims the landed Session.
		gone := errors.As(err, &se) && ((t.ksid != "" && se.Code == connect.CodeNotFound) ||
			(t.ksid == "" && (createHitDeleted(se) || se.Code == connect.CodeAlreadyExists)))
		switch {
		case err != nil && !gone:
			return "", err
		case err == nil && sessionEnded(sess):
			gone = true
		}
		if !gone {
			return t.readyKagentSession(ctx, sess)
		}
		if t.d.WorkspaceID != nil {
			return "", errWorkspaceSessionGone
		}
		if t.ksid != "" {
			// A task's Session carries the task's native context; a fresh one would get this message
			// without its brief or history. Fail it instead, so the task is retried, not silently reset.
			if owned, err := t.taskOwned(ctx); err != nil {
				return "", err
			} else if owned {
				return "", errTaskSessionGone
			}
		}
		if replaced {
			return "", errors.New("the replacement kagent session is already gone")
		}
		if err := t.replaceKagentSession(ctx); err != nil {
			return "", err
		}
	}
}

// workspacePrepared returns nil when the workspace needs no preparation or kagent has confirmed it.
// kagent admits nothing to a prepared-workspace Session before then, and refuses a send with an
// error that looks like a bad reply, so callers wait for it instead of sending.
func (t *turn) workspacePrepared(ctx context.Context) error {
	p, err := dbq.New(t.s.Pool).GetWorkspacePreparation(ctx, *t.d.WorkspaceID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	case p.State == dbstate.PreparationFailed:
		return fmt.Errorf("%w: %s", errWorkspacePreparationFailed, p.Detail)
	case p.State != dbstate.PreparationConfirmed:
		return errWorkspacePreparing
	}
	return nil
}

// Failures of a workspace session's send that wait for the workspace or that no retry fixes.
var (
	errWorkspaceNotReady    = errors.New("the workspace has no kagent session yet")
	errWorkspaceSessionGone = errors.New("the workspace's kagent session no longer exists")
	// errWorkspacePreparing waits for kagent to confirm the workspace's preparation.
	errWorkspacePreparing = errors.New("the workspace is not prepared yet")
	// errWorkspacePreparationFailed is final: the session must be replaced.
	errWorkspacePreparationFailed = errors.New("workspace preparation failed; replace the session")
	// errTaskSessionGone is final: a task's kagent Session no longer exists, and with it the task's
	// native context. The task is retried rather than given a new, empty Session.
	errTaskSessionGone = errors.New("the task's kagent session no longer exists, so its context is lost; retry the task")
)

// taskOwned reports whether the delivery's session belongs to a task attempt.
func (t *turn) taskOwned(ctx context.Context) (bool, error) {
	_, err := dbq.New(t.s.Pool).GetSessionTaskAttemptState(ctx, &t.d.SessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// createHitDeleted reports a create that kagent refused because its request id belongs to a
// Session that has since been deleted. kagent answers FAILED_PRECONDITION for it; ALREADY_EXISTS is
// its idempotency conflict, which never mentions a deletion.
func createHitDeleted(e *kagent.SessionError) bool {
	return e.Code == connect.CodeFailedPrecondition && strings.Contains(strings.ToLower(e.Detail), "deleted")
}

func sessionEnded(s *kagentapi.Session) bool {
	st := s.GetState()
	return st == kagentapi.RuntimeState_RUNTIME_STATE_DELETING || st == kagentapi.RuntimeState_RUNTIME_STATE_DELETED
}

// createKagentSession creates the Session under the binding's request id and stores it. The create
// is idempotent by request id.
func (t *turn) createKagentSession(ctx context.Context) (*kagentapi.Session, error) {
	reqID := "mainloop-session-" + t.d.SessionID
	if t.d.KagentRequestID != nil && *t.d.KagentRequestID != "" {
		reqID = *t.d.KagentRequestID
	}
	name := "Mainloop main thread"
	if dbstate.BindingRole(t.d.BindingRole) != dbstate.RoleMain {
		name = sessionName(t.d.SessionTitle)
	}
	// The binding's MCP credential is published first, outside any transaction, and referenced on
	// the create. Issue is idempotent, so a retried or replayed create reuses it. It runs before the
	// request is recorded so a failure here leaves no create marker behind.
	creds, err := t.mcpCredentials(ctx)
	if err != nil {
		return nil, err
	}
	// The dotfiles are pinned to this request before it is sent, so a retry sends the same ones.
	var dots *kagentapi.Dotfiles
	if t.s.Dotfiles != nil {
		p, err := t.s.Dotfiles.Pin(ctx, t.d.SessionID, reqID, mcpOriginOf(creds, t.s.MCPOrigin))
		if err != nil {
			return nil, err
		}
		dots = p.Request()
	}
	// Record the request before the call: from now on the binding may own a Session whose id is not
	// stored, which the orphan sweep must not delete.
	id, owner, attempts := t.fence()
	if err := lost(dbq.New(t.s.Pool).MarkCreateRequested(ctx, dbq.MarkCreateRequestedParams{
		ID: id, LeaseOwner: owner, Attempts: attempts, CreateRequestID: &reqID, RequestID: t.d.KagentRequestID,
		AgentNamespace: &t.agent.Namespace, AgentName: &t.agent.Name,
	})); err != nil {
		return nil, fmt.Errorf("record the create request: %w", err)
	}
	if err := t.checkSendFence(ctx); err != nil {
		return nil, err
	}
	sess, err := t.s.Kagent.CreateSession(ctx, &kagentapi.CreateSessionRequest{
		Agent:       &kagentapi.ResourceReference{Namespace: t.agent.Namespace, Name: t.agent.Name},
		RequestId:   reqID,
		Name:        name,
		Credentials: creds,
		Dotfiles:    dots,
	})
	if err != nil {
		// A create kagent refused before reserving anything leaves the first-use pin unproven, so
		// a configuration fix takes effect on the next create.
		var se *kagent.SessionError
		if errors.As(err, &se) && createRejectedBeforeReservation(se) {
			if _, cerr := dbq.New(t.s.Pool).ClearUnprovenMainPin(ctx, dbq.ClearUnprovenMainPinParams{
				ID: id, LeaseOwner: owner, Attempts: attempts, AgentNamespace: &t.agent.Namespace, AgentName: &t.agent.Name,
			}); cerr != nil {
				err = errors.Join(err, fmt.Errorf("clear the unproven Agent pin: %w", cerr))
			}
		}
		return nil, err
	}
	if err := lost(dbq.New(t.s.Pool).SetDeliveryKagentSession(ctx, dbq.SetDeliveryKagentSessionParams{
		ID: id, LeaseOwner: owner, Attempts: attempts,
		KagentSessionID: &sess.Id, RequestID: t.d.KagentRequestID,
	})); err != nil {
		return nil, fmt.Errorf("store kagent session: %w", err)
	}
	t.ksid = sess.Id
	return sess, nil
}

// replaceKagentSession forgets the Session kagent no longer has and picks a new create request id,
// in one write fenced on the delivery's claim and on the values it read.
func (t *turn) replaceKagentSession(ctx context.Context) error {
	id, owner, attempts := t.fence()
	var old *string
	if t.ksid != "" {
		old = &t.ksid
	}
	newReq := uuid.NewString()
	if err := lost(dbq.New(t.s.Pool).ReplaceDeliveryKagentSession(ctx, dbq.ReplaceDeliveryKagentSessionParams{
		ID: id, LeaseOwner: owner, Attempts: attempts, NewRequestID: &newReq,
		OldSessionID: old, OldRequestID: t.d.KagentRequestID,
	})); err != nil {
		return fmt.Errorf("replace kagent session: %w", err)
	}
	t.s.log().WarnContext(ctx, "kagent session is gone; a new one will be created",
		"session_id", t.d.SessionID, "old_kagent_session", t.ksid)
	t.ksid, t.d.KagentRequestID = "", &newReq
	return nil
}

// readyKagentSession returns the Session's id once kagent reports it ready, polling one that is
// starting or that kagent is settling until Opts.ReadyWait. A sleeping Session is READY: kagent parks
// an idle Actor itself and the send wakes it, so nothing is resumed here.
//
// A Session whose runtime crashed and that kagent admitted to crash recovery
// ([kagent.CrashRecoverable]) is reverted: kagent may have tried once and failed (its node was
// down), and only a RevertSession call retries it. The revert keeps the Session and its context,
// restored to its last durable snapshot. At most maxReverts calls are made per delivery attempt, with
// a short backoff inside the same ReadyWait; after that the Session's failure is returned as before,
// and the delivery's own retries try again. A revert kagent says can never succeed ends at once with
// errSessionUnrecoverable. A FAILED Session with any other operation fails at once, as it always has.
func (t *turn) readyKagentSession(ctx context.Context, sess *kagentapi.Session) (string, error) {
	wait := t.s.opts().ReadyWait
	poll := min(max(wait/20, 10*time.Millisecond), time.Second)
	deadline := time.Now().Add(wait)
	reverts := 0
	for {
		if err := t.checkSendFence(ctx); err != nil {
			return "", err
		}
		pause := poll
		switch st := sess.GetState(); {
		case st == kagentapi.RuntimeState_RUNTIME_STATE_READY && !changing(sess):
			return sess.GetId(), nil
		case kagent.CrashRecoverable(sess):
			if reverts >= maxReverts || !time.Now().Before(deadline) {
				return "", errSessionFailed
			}
			reverts++
			reverted, err := t.s.Kagent.RevertSession(ctx, t.ksid)
			var se *kagent.SessionError
			switch {
			case err == nil && !kagent.CrashRecoverable(reverted):
				sess = reverted // reverted, or under way: settle it as any other Session
				continue
			case err == nil:
				// The reply joined a revert kagent has not finished; read it again after a backoff.
			case ctx.Err() != nil:
				return "", ctx.Err()
			case errors.As(err, &se) && se.Code == connect.CodeFailedPrecondition:
				return "", fmt.Errorf("%w: %s", errSessionUnrecoverable, se.Detail)
			default:
				// Interrupted, or another lifecycle operation is active (Aborted): read the Session
				// again after a backoff, and revert again if it is still crashed.
				t.s.log().WarnContext(ctx, "revert of a crashed kagent session failed",
					"session_id", t.d.SessionID, "kagent_session", t.ksid, "attempt", reverts, "error", err)
			}
			pause = poll << reverts
		case st == kagentapi.RuntimeState_RUNTIME_STATE_FAILED:
			return "", errSessionFailed
		case st == kagentapi.RuntimeState_RUNTIME_STATE_DELETING, st == kagentapi.RuntimeState_RUNTIME_STATE_DELETED:
			return "", errors.New("the kagent session is being deleted")
		}
		now := time.Now()
		if !now.Before(deadline) {
			if kagent.CrashRecoverable(sess) {
				return "", errSessionFailed
			}
			return "", fmt.Errorf("the kagent session is not ready after %s (%s)", wait, sess.GetState())
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(min(pause, deadline.Sub(now))):
		}
		if err := t.checkSendFence(ctx); err != nil {
			return "", err
		}
		var err error
		if sess, err = t.s.Kagent.GetSession(ctx, t.ksid); err != nil {
			return "", err
		}
	}
}

// maxReverts bounds the RevertSession calls one delivery attempt makes for a crashed Session. A
// revert that fails only because the node is still down is retried by the delivery's own backoff,
// so a handful here is enough to ride out a brief interruption without hammering kagent.
const maxReverts = 3

var (
	// errSessionFailed is a kagent Session that failed and that this attempt could not recover.
	errSessionFailed = errors.New("the kagent session has failed")
	// errSessionUnrecoverable is final: kagent says the crashed runtime can never be reverted, so the
	// Session must be deleted and replaced.
	errSessionUnrecoverable = fmt.Errorf("%w: kagent cannot revert its crashed runtime", errSessionFailed)
)

// sessionName is the display name of a kagent Session made for a session: its title, cut short.
func sessionName(title string) string {
	title = strings.TrimSpace(title)
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80])
	}
	if title == "" {
		return "Mainloop session"
	}
	return title
}

// changing reports a Session with an operation in progress (creating, deleting, or kagent's own
// suspend, resume or revert): a READY Session is not settled until the operation is over, as in the Python path.
func changing(s *kagentapi.Session) bool {
	switch s.GetOperation() {
	case kagentapi.RuntimeOperation_RUNTIME_OPERATION_UNSPECIFIED, kagentapi.RuntimeOperation_RUNTIME_OPERATION_NONE:
		return false
	}
	return true
}

// send delivers a recorded message for the first time.
func (t *turn) send(ctx context.Context) (reconcile.Outcome, error) {
	images, err := t.images(ctx)
	if err != nil {
		return reconcile.Retry(), err
	}
	files, err := t.files(ctx)
	if err != nil {
		return reconcile.Retry(), err
	}
	if t.d.Content == "" && len(images) == 0 && len(files) == 0 {
		return t.settle(ctx, dbstate.DeliveryFailed, "the message text is missing", nil, false)
	}
	ksid, err := t.ensureKagentSession(ctx)
	if err != nil {
		if errors.Is(err, errTaskSessionStopped) {
			return t.settle(ctx, dbstate.DeliveryCancelled, NotSentPrefix+"the task attempt has stopped", nil, false)
		}
		if ctx.Err() != nil {
			return reconcile.Retry(), ctx.Err()
		}
		if errors.Is(err, reconcile.ErrLeaseLost) {
			return reconcile.Retry(), err
		}
		if errors.Is(err, errWorkspaceNotReady) || errors.Is(err, errWorkspacePreparing) {
			// The workspace is still being made, so the delivery waits. A workspace that never gets its
			// Session would hold the turn open for ever, so the wait has an end.
			age := time.Since(t.d.CreatedAt)
			if hold := t.s.opts().UncertainHold; age > hold {
				return t.settle(ctx, dbstate.DeliveryFailed,
					NotSentPrefix+"the workspace was not ready after "+hold.String()+": "+err.Error(), nil, false)
			}
			t.s.log().WarnContext(ctx, "delivery is waiting for its workspace",
				"message_id", t.c.ID, "workspace", *t.d.WorkspaceID, "age", age.Round(time.Second), "waiting_for", err.Error())
			return reconcile.RetryAfter(t.s.opts().UncertainRecheck), nil
		}
		if errors.Is(err, agentauth.ErrCleanupPending) || errors.Is(err, agentauth.ErrRevoked) {
			// The binding's previous credential Secret is still being deleted, or a revoke landed
			// mid-publish. Both clear on their own, so this waits without using up an attempt.
			t.s.log().WarnContext(ctx, "delivery is waiting for its MCP credential", "message_id", t.c.ID, "error", err)
			return reconcile.RetryAfter(t.s.opts().UncertainRecheck), nil
		}
		if errors.Is(err, agentauth.ErrBindingEnded) || errors.Is(err, agentauth.ErrInvalidGrant) {
			return t.settle(ctx, dbstate.DeliveryFailed, NotSentPrefix+err.Error(), nil, false)
		}
		var cfg *kagent.ConfigError
		if errors.As(err, &cfg) || errors.Is(err, errWorkspaceSessionGone) || errors.Is(err, errTaskSessionGone) ||
			errors.Is(err, errWorkspacePreparationFailed) || errors.Is(err, errSessionUnrecoverable) {
			return t.settle(ctx, dbstate.DeliveryFailed,
				NotSentPrefix+"could not prepare the kagent session: "+err.Error(), nil, false)
		}
		// Failures are counted apart from claims: waiting for a credential cleanup or recovering a
		// lease claims the row again without being a failure.
		failures, ferr := dbq.New(t.s.Pool).NoteCreateFailure(ctx, dbq.NoteCreateFailureParams{
			ID: t.c.ID, LeaseOwner: &t.c.Owner, Attempts: int32(t.c.Attempts)}) //nolint:gosec // a small counter
		if errors.Is(ferr, pgx.ErrNoRows) {
			return reconcile.Retry(), reconcile.ErrLeaseLost
		}
		if ferr != nil {
			return reconcile.Retry(), fmt.Errorf("count the create failure: %w", ferr)
		}
		if int(failures) >= createAttempts {
			return t.settle(ctx, dbstate.DeliveryFailed,
				NotSentPrefix+"could not prepare the kagent session: "+err.Error(), nil, false)
		}
		t.s.log().WarnContext(ctx, "prepare kagent session failed", "message_id", t.c.ID, "error", err)
		return reconcile.RetryAfter(min(createBackoff<<(failures-1), createBackoffM)), nil
	}

	// This committed decision orders the send before or after the attempt's stop. Once admitted,
	// send without another fence read; stop confirmation waits for this delivery to resolve.
	text, err := t.decideSend(ctx, ksid)
	if err != nil {
		if errors.Is(err, errTaskSessionStopped) {
			return t.settle(ctx, dbstate.DeliveryCancelled, NotSentPrefix+"the task attempt has stopped", nil, false)
		}
		return reconcile.Retry(), err
	}
	t.cur, t.ksid = dbstate.DeliverySending, ksid
	text, parts := withFiles(text, files)
	metadata := turnMetadata(t.s.turnModelEffort(t.d))
	var sendErr error
	t.s.Progress.Begin(t.progressRef())
	for ev, err := range t.s.Kagent.SendMessage(ctx, t.agent, kagent.SendParams{
		Text: text, MessageID: t.c.ID, ContextID: ksid, Images: images, Files: parts, Metadata: metadata,
	}) {
		if err != nil {
			sendErr = err
			break
		}
		if tid := string(ev.TaskInfo().TaskID); tid != "" && t.taskID == "" {
			if err := t.markDelivered(ctx, tid); err != nil {
				return reconcile.Retry(), err
			}
		}
		t.s.Progress.Observe(t.progressRef(), ev)
		t.noteActivity(ctx, ev, true)
	}

	switch {
	case ctx.Err() != nil:
		// The lease was lost or the process is stopping. The row stays sending (or delivered), and
		// whoever claims it next looks the message up.
		return reconcile.Retry(), ctx.Err()
	case t.taskID != "":
		return t.refresh(ctx)
	case sendErr == nil:
		return t.undecided(ctx, "the stream ended without a task; the message is looked up, not sent again")
	}
	var cfg *kagent.ConfigError
	var rejected *kagent.A2AError
	switch {
	case kagent.NotSent(sendErr):
		if out, ok, err := t.awaitRuntimeCapacity(ctx, sendErr); ok || err != nil {
			return out, err
		}
		return t.settle(ctx, dbstate.DeliveryFailed, NotSentPrefix+sendErr.Error(), nil, false)
	case errors.As(sendErr, &cfg):
		return t.settle(ctx, dbstate.DeliveryFailed, NotSentPrefix+sendErr.Error(), nil, false)
	case errors.As(sendErr, &rejected):
		return t.settle(ctx, dbstate.DeliveryFailed, "send rejected: "+sendErr.Error(), nil, false)
	}
	return t.undecided(ctx, "the send may have reached kagent: "+sendErr.Error())
}

// awaitRuntimeCapacity handles a send kagent did not accept because Substrate may have no free worker
// for the session's actor (docs/specs/sessions.md#runtime-capacity). The delivery is put back to
// recorded and tried again later instead of failed, when:
//   - the session is the current attempt of a task given an overflow slot that still waits for
//     runtime capacity (docs/specs/tasks.md#capacity); the tasks runtime-wait sweep bounds that wait;
//   - the session is new (kagent has accepted none of its messages) and started within CapacityWait:
//     its first send wakes its actor, and a full worker frees room once an idle actor is suspended;
//   - kagent says the send found no worker with room (cause runtime_capacity), for CapacityWait from the
//     message's record.
//
// ok is false when the session is not waiting.
func (t *turn) awaitRuntimeCapacity(ctx context.Context, sendErr error) (reconcile.Outcome, bool, error) {
	q := dbq.New(t.s.Pool)
	waiting, err := q.SessionAwaitsRuntimeCapacity(ctx, &t.d.SessionID)
	if err == nil && !waiting {
		wait := t.s.opts().CapacityWait
		waiting, err = q.SessionAwaitsFirstRuntime(ctx, dbq.SessionAwaitsFirstRuntimeParams{SessionID: t.d.SessionID, WindowSeconds: wait.Seconds()})
		if err == nil && !waiting && kagent.NoCapacity(sendErr) {
			waiting = time.Since(t.d.CreatedAt) < wait
		}
	}
	if err != nil {
		return reconcile.Retry(), false, err
	}
	if !waiting {
		return reconcile.Outcome{}, false, nil
	}
	id, owner, attempts := t.fence()
	d := safeDetail("waiting for runtime capacity: " + sendErr.Error())
	if err := lost(q.RequeueDeliveryForCapacity(ctx, dbq.RequeueDeliveryForCapacityParams{
		ID: id, LeaseOwner: owner, Attempts: attempts, Detail: &d,
	})); err != nil {
		return reconcile.Retry(), false, err
	}
	t.cur = dbstate.DeliveryRecorded
	t.s.Progress.EndMessage(t.c.ID)
	t.s.log().InfoContext(ctx, "send not accepted while the task waits for runtime capacity; it is tried again",
		"session_id", t.d.SessionID, "message_id", t.c.ID, "error", sendErr)
	// kagent's hint, when it gives one, says when room may be back.
	return reconcile.RetryAfter(max(t.s.opts().CapacityRecheck, kagent.RetryAfterHint(sendErr))), true, nil
}

// decideSend locks the attempt before the delivery and commits before native I/O. The session's
// send lock also serializes cancellation with admission. A crash after commit is observed, never
// replayed, by the next delivery claimer. It returns the text to send, frozen on the row in the same
// transaction when it differs from the message (see frozenText).
// images loads the message's pasted images, oldest first, to build into the turn's multimodal
// parts alongside its text. A worker session's message never has any.
func (t *turn) images(ctx context.Context) ([]kagent.ImageAttachment, error) {
	rows, err := dbq.New(t.s.Pool).ListMessageImagesByMessage(ctx, t.c.ID)
	if err != nil {
		return nil, fmt.Errorf("load message images: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	images := make([]kagent.ImageAttachment, len(rows))
	for i, r := range rows {
		images[i] = kagent.ImageAttachment{Data: r.Data, MediaType: r.MediaType}
	}
	return images, nil
}

// files loads the message's attached files, oldest first.
func (t *turn) files(ctx context.Context) ([]attachedFile, error) {
	rows, err := dbq.New(t.s.Pool).ListMessageFilesByMessage(ctx, t.c.ID)
	if err != nil {
		return nil, fmt.Errorf("load message files: %w", err)
	}
	files := make([]attachedFile, len(rows))
	for i, r := range rows {
		files[i] = attachedFile{Name: r.Name, MediaType: r.MediaType, Data: r.Data}
	}
	return files, nil
}

func (t *turn) decideSend(ctx context.Context, ksid string) (string, error) {
	text := t.d.Content
	err := db.InTx(ctx, t.s.Pool, func(tx pgx.Tx) error {
		if err := db.XactLock(ctx, tx, "mainloop:send:"+t.d.SessionID); err != nil {
			return err
		}
		q := dbq.New(tx)
		if err := checkTaskSendFence(ctx, q, t.d.SessionID); err != nil {
			return err
		}
		frozen, given, err := t.frozenText(ctx, q)
		if err != nil {
			return err
		}
		// A session's first send of this message also carries any change to its context: a task's
		// project instructions and memory, and every session's owner memory. A main whose context
		// block was just rendered has its owner memory in it. A resend keeps the text and the record
		// the first send froze.
		var project *projectGiven
		var ownerSeq *int64
		if t.d.SentText == nil {
			if given != nil {
				ownerSeq = given.ownerMemorySeq
			} else {
				body, p, err := t.projectUpdate(ctx, q)
				if err != nil {
					return err
				}
				project = p
				// Owner memory gets what room the project's part leaves, and records only the
				// sequence it gave whole.
				owner, err := t.ownerUpdate(ctx, q, projectcontext.Room(body))
				if err != nil {
					return err
				}
				if owner.Changed {
					ownerSeq, body = &owner.Seq, body+owner.Text
				}
				if project != nil || ownerSeq != nil || owner.More {
					// Frozen even when nothing readable changed, so the record and the text go together.
					withUpdate := t.d.Content
					if block := projectcontext.Block(body, owner.More); block != "" {
						withUpdate = block + newMessageMarker + "\n" + t.d.Content
					}
					frozen = &withUpdate
				}
			}
		}
		if frozen != nil {
			text = *frozen
		}
		send := dbq.MarkDeliverySendingParams{
			KagentSessionID: &ksid, SentText: frozen, GivenOwnerMemorySeq: ownerSeq,
		}
		if project != nil {
			send.GivenInstructionsVersion, send.GivenMemorySeq = &project.instructionsVersion, &project.memorySeq
		}
		id, owner, attempts := t.fence()
		send.ID, send.LeaseOwner, send.Attempts = id, owner, attempts
		// The delivery row is written before the binding row, the order stop and settle take them in.
		if err := lost(q.MarkDeliverySending(ctx, send)); err != nil {
			return err
		}
		if given == nil {
			return nil
		}
		return t.recordGiven(ctx, q, given)
	})
	return text, err
}

// recordGiven writes what the frozen text gave the Session on its binding, in the same transaction.
// Under the send lock the binding was read as needing it, so a miss means it moved; the transaction
// rolls back, and the next attempt renders again.
func (t *turn) recordGiven(ctx context.Context, q *dbq.Queries, given *givenContext) error {
	version := int32(agentcontext.Version)
	var n int64
	var err error
	if given.standingHash != nil {
		n, err = q.SetBindingStandingHash(ctx, dbq.SetBindingStandingHashParams{
			SessionID: t.d.SessionID, StandingHash: given.standingHash, GuidanceVersion: version, DeliveryID: t.c.ID,
		})
	} else {
		n, err = q.SetBindingGuidanceVersion(ctx, dbq.SetBindingGuidanceVersionParams{
			SessionID: t.d.SessionID, GuidanceVersion: version, DeliveryID: t.c.ID,
		})
	}
	if err != nil {
		return fmt.Errorf("record standing context: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("record standing context: binding changed (%d rows)", n)
	}
	return nil
}

func (t *turn) checkSendFence(ctx context.Context) error {
	return checkTaskSendFence(ctx, dbq.New(t.s.Pool), t.d.SessionID)
}

// errOpenTurn means another delivery of the session is open, so this one cannot become delivered.
var errOpenTurn = errors.New("sessions: another turn is open")

func (t *turn) markDelivered(ctx context.Context, taskID string) error {
	id, owner, attempts := t.fence()
	ref := "a2a:task/" + taskID
	n, err := dbq.New(t.s.Pool).MarkDeliveryDelivered(ctx, dbq.MarkDeliveryDeliveredParams{
		ID: id, LeaseOwner: owner, Attempts: attempts, TaskID: &taskID, EvidenceRef: &ref,
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return errOpenTurn
	}
	if err := lost(n, err); err != nil {
		return err
	}
	t.cur, t.taskID = dbstate.DeliveryDelivered, taskID
	return nil
}

func (t *turn) markUncertain(ctx context.Context, detail string) error {
	id, owner, attempts := t.fence()
	d := safeDetail(detail)
	if err := lost(dbq.New(t.s.Pool).MarkDeliveryUncertain(ctx, dbq.MarkDeliveryUncertainParams{
		ID: id, LeaseOwner: owner, Attempts: attempts, Detail: &d,
	})); err != nil {
		return err
	}
	t.cur, t.uncertainSince = dbstate.DeliveryUncertain, time.Now()
	t.s.log().WarnContext(ctx, "delivery uncertain; it is looked up, not sent again",
		"session_id", t.d.SessionID, "message_id", t.c.ID, "detail", d)
	return nil
}

// undecided is a delivery whose fate kagent has not shown. It becomes uncertain and is looked up
// now and again, never sent again. Once the hold is over and no task shows the message, it fails,
// and the owner may send the message again.
func (t *turn) undecided(ctx context.Context, reason string) (reconcile.Outcome, error) {
	o := t.s.opts()
	if t.cur != dbstate.DeliveryUncertain {
		if err := t.markUncertain(ctx, reason); err != nil {
			return reconcile.Retry(), err
		}
		return t.observe(ctx)
	}
	if time.Since(t.uncertainSince) > o.UncertainHold {
		return t.settle(ctx, dbstate.DeliveryFailed,
			"kagent shows no task for this message after "+o.UncertainHold.String()+"; it was not sent again", nil, false)
	}
	return reconcile.RetryAfter(o.UncertainRecheck), nil
}

// observe settles a delivery that was sent, or may have been, by looking at kagent.
func (t *turn) observe(ctx context.Context) (reconcile.Outcome, error) {
	if t.cur == dbstate.DeliverySending {
		// The process that was sending stopped before it saw the outcome.
		if err := t.markUncertain(ctx, "the process that was sending stopped; the message is looked up, not sent again"); err != nil {
			return reconcile.Retry(), err
		}
	}
	if t.taskID != "" {
		return t.refresh(ctx)
	}
	ksid := t.ksid
	if ksid == "" {
		// Nothing can have been sent to a session that was never created.
		return t.settle(ctx, dbstate.DeliveryFailed, NotSentPrefix+"the kagent session was never created", nil, false)
	}
	task, found, err := t.s.Kagent.FindTaskForMessage(ctx, t.agent, ksid, t.c.ID)
	switch {
	case ctx.Err() != nil:
		return reconcile.Retry(), ctx.Err()
	case err != nil && !found:
		t.s.log().WarnContext(ctx, "look up message failed", "message_id", t.c.ID, "error", err)
		return t.lookAgainLater(ctx, t.s.opts().UncertainRecheck)
	case found && task == nil:
		// The message is in a task, but reading the task failed. It was sent: do not decide yet.
		t.s.log().WarnContext(ctx, "read task failed", "message_id", t.c.ID, "error", err)
		return t.lookAgainLater(ctx, t.s.opts().UncertainRecheck)
	case !found:
		if t.s.kagentSessionGone(ctx, ksid) {
			return t.settle(ctx, dbstate.DeliveryFailed, sessionGoneDetail, nil, false)
		}
		return t.undecided(ctx, "no task shows this message; it is looked up, not sent again")
	}
	return t.adopt(ctx, task)
}

// sessionGoneDetail is the reason of a turn whose kagent Session kagent no longer has.
const sessionGoneDetail = "the kagent session no longer exists, so this turn cannot finish; it was not sent again"

// refresh reads the delivery's task and carries on from there.
func (t *turn) refresh(ctx context.Context) (reconcile.Outcome, error) {
	task, err := t.s.Kagent.GetTask(ctx, t.agent, t.taskID)
	var gone *kagent.TaskNotFound
	switch {
	case ctx.Err() != nil:
		return reconcile.Retry(), ctx.Err()
	case errors.As(err, &gone):
		if t.s.kagentSessionGone(ctx, t.ksid) {
			// The task and its Session are both gone (deleted out of band, or the runtime lost them):
			// nothing can still be running it, so the turn fails now instead of holding the queue for
			// the uncertain hold. It is not sent again.
			return t.settle(ctx, dbstate.DeliveryFailed, sessionGoneDetail, nil, false)
		}
		if t.cur != dbstate.DeliveryUncertain {
			if err := t.markUncertain(ctx, "the task no longer exists in kagent; the message is not sent again"); err != nil {
				return reconcile.Retry(), err
			}
		}
		return t.undecided(ctx, "")
	case err != nil:
		t.s.log().WarnContext(ctx, "read task failed", "message_id", t.c.ID, "task_id", t.taskID, "error", err)
		return t.lookAgainLater(ctx, t.errorDelay())
	}
	return t.adopt(ctx, task)
}

// holdNote is the detail an uncertain delivery gets once its hold is over.
const holdNote = "delivery unknown: no task showed this message within the hold and it was not sent again; " +
	"check the reply and send again if needed"

// lookAgainLater schedules the next lookup of an unresolved delivery after a failed one. An
// uncertain delivery stops blocking sends when its hold is over, whether or not the lookups work,
// so the lookup is also scheduled for the moment the hold ends and the change is announced once.
func (t *turn) lookAgainLater(ctx context.Context, delay time.Duration) (reconcile.Outcome, error) {
	if t.cur != dbstate.DeliveryUncertain {
		return reconcile.RetryAfter(delay), nil
	}
	hold := t.s.opts().UncertainHold
	remaining := hold - time.Since(t.uncertainSince)
	if remaining > 0 {
		return reconcile.RetryAfter(min(delay, remaining+10*time.Millisecond)), nil
	}
	err := events.InTxPublish(ctx, t.s.Pool, func(tx pgx.Tx) ([]events.Draft, error) {
		id, owner, attempts := t.fence()
		note := holdNote
		n, err := dbq.New(tx).NoteHoldPassed(ctx, dbq.NoteHoldPassedParams{
			ID: id, LeaseOwner: owner, Attempts: attempts, Detail: &note,
		})
		if err != nil || n == 0 {
			return nil, err // already announced, or the claim moved on
		}
		return []events.Draft{{
			UserID: t.d.UserID, Type: events.TypeSessionMessage,
			Payload: api.EventSessionMessage{
				SessionId: t.d.SessionID, MessageId: t.c.ID, Role: api.EventSessionMessageRoleAssistant,
			},
		}}, nil
	})
	if err != nil && !errors.Is(err, reconcile.ErrLeaseLost) {
		t.s.log().WarnContext(ctx, "announce the end of the hold failed", "message_id", t.c.ID, "error", err)
	}
	return reconcile.RetryAfter(delay), nil
}

// backoff is base doubled per attempt after the first, up to ceil. Attempts count claims of the
// row, so a row that keeps coming back waits longer each time.
func backoff(base, ceil time.Duration, attempts int) time.Duration {
	d := base
	for i := 1; i < attempts && d < ceil; i++ {
		d *= 2
	}
	return min(d, max(ceil, base))
}

// errorDelay is the wait before reading a task again after a failed read: the uncertain recheck
// for an unresolved delivery, else a backoff from FollowPoll up to that same recheck delay.
func (t *turn) errorDelay() time.Duration {
	o := t.s.opts()
	if t.cur == dbstate.DeliveryUncertain {
		return o.UncertainRecheck
	}
	return backoff(o.FollowPoll, o.UncertainRecheck, t.c.Attempts)
}

// parkedDelay is the wait before looking again at a task parked for someone's answer. It can wait
// a long time, so it backs off from FollowPoll up to Opts.ParkedMax instead of reading every poll.
func (t *turn) parkedDelay() time.Duration {
	o := t.s.opts()
	return backoff(o.FollowPoll, o.ParkedMax, t.c.Attempts)
}

// hintHITL marks the session due for the HITL observer's next sweep. It is called for input-required parks only,
// the state a HITL ask parks in. It is only a hint: it is one
// short write with no transaction open, and a failure is logged, not returned, since the observer's
// periodic scan finds the request anyway.
func (t *turn) hintHITL(ctx context.Context, task *a2a.Task) {
	if t.ksid == "" {
		return
	}
	if err := hitl.RequestScan(ctx, t.s.Pool, t.ksid, string(task.ID)); err != nil && ctx.Err() == nil {
		t.s.log().WarnContext(ctx, "hint the hitl observer failed", "message_id", t.c.ID, "task_id", task.ID, "error", err)
	}
}

// adopt records that the message has a task and moves the turn along: finalize a finished task,
// wait on a parked one, follow a running one.
func (t *turn) adopt(ctx context.Context, task *a2a.Task) (reconcile.Outcome, error) {
	if t.cur != dbstate.DeliveryDelivered || t.taskID != string(task.ID) {
		if err := t.markDelivered(ctx, string(task.ID)); errors.Is(err, errOpenTurn) {
			t.s.log().WarnContext(ctx, "message has a task but another turn is open", "message_id", t.c.ID)
			return reconcile.RetryAfter(t.s.opts().UncertainRecheck), nil
		} else if err != nil {
			return reconcile.Retry(), err
		}
	}
	return t.advance(ctx, task, true)
}

func (t *turn) advance(ctx context.Context, task *a2a.Task, follow bool) (reconcile.Outcome, error) {
	switch st := normState(task.Status.State); {
	case st == "completed":
		return t.settle(ctx, dbstate.DeliveryCompleted, "", task, false)
	case st == "canceled":
		return t.settle(ctx, dbstate.DeliveryCancelled, "the turn was stopped", task, false)
	case st == "failed" || st == "rejected":
		return t.settle(ctx, dbstate.DeliveryFailed, "task "+st+": "+statusText(task), task, st == "failed")
	case st == "input_required" || st == "auth_required":
		// Parked for someone else: it keeps the session's turn open until it is answered, which can
		// take long, so look again less and less often. An input-required park may be a HITL ask: tell
		// the observer to list this session's tasks now, so the owner sees the request at once instead
		// of after its scan period. The observer adopts nothing for auth-required, so that one is not hinted.
		t.s.Progress.Observe(t.progressRef(), task)
		t.noteActivity(ctx, task, false)
		if st == "input_required" {
			t.hintHITL(ctx, task)
		}
		return reconcile.RetryAfter(t.parkedDelay()), nil
	case !follow:
		// Still running after we followed it to the end of its stream: look again soon.
		return reconcile.RetryAfter(t.s.opts().FollowPoll), nil
	}
	t.s.Progress.Begin(t.progressRef())
	// The first event of a subscription is the task as it stands: it shows what the task is doing,
	// but it is no sign of new activity, so a resubscribe to a silent task does not reset its stall
	// clock.
	first := true
	for ev, err := range t.s.Kagent.SubscribeToTask(ctx, t.agent, string(task.ID)) {
		if err != nil || endsTask(ev) {
			break
		}
		t.s.Progress.Observe(t.progressRef(), ev)
		t.noteActivity(ctx, ev, !first)
		first = false
	}
	if ctx.Err() != nil {
		return reconcile.Retry(), ctx.Err()
	}
	fresh, err := t.s.Kagent.GetTask(ctx, t.agent, string(task.ID))
	if err != nil {
		t.s.log().WarnContext(ctx, "read task failed", "message_id", t.c.ID, "task_id", t.taskID, "error", err)
		return reconcile.RetryAfter(t.errorDelay()), nil
	}
	return t.advance(ctx, fresh, false)
}

// TurnStoppedNote closes the conversation message of a stopped turn.
const TurnStoppedNote = "This turn was stopped before it finished."

// stopNoteID derives the id of a stopped turn's message, so settling a cancellation twice (a stop
// and a stream that saw it) writes it once.
func stopNoteID(messageID string) string {
	return uuid.NewSHA1(assistantNS, []byte("turn-cancelled:"+messageID)).String()
}

// stoppedMessage is the conversation message of a stopped turn: the partial reply, then the note.
// The note is always the last paragraph, so a client can show the text above it as stopped.
func stoppedMessage(partial string) string {
	partial = strings.TrimSpace(partial)
	if partial == "" {
		return TurnStoppedNote
	}
	return partial + "\n\n" + TurnStoppedNote
}

// ended is how a delivery ended, as far as the rest of the conversation is concerned.
type ended struct {
	sessionID, userID, messageID string
	final                        dbstate.DeliveryState
	// task is the delivery's task, when it had one; its text is mirrored.
	task *a2a.Task
	// partial is the reply streamed before a stop, kept above the stop note.
	partial string
}

// writeEnded writes everything that goes with a delivery ending, in the transaction that ends it:
// the mirrored reply (the whole reply for a completed task, and whatever the agent had produced for
// a failed one), or for a cancelled turn the partial reply and the stop note in one message and the
// queue hold; the turn count; the session status. It returns the id of the message the
// session:message event names: when nothing was mirrored, the user message the turn answered.
func writeEnded(ctx context.Context, q *dbq.Queries, e ended) (string, error) {
	eventMessage := e.messageID
	switch {
	case e.final == dbstate.DeliveryCancelled:
		partial := e.partial
		if partial == "" && e.task != nil {
			partial = artifactText(e.task)
		}
		mid := stopNoteID(e.messageID)
		if _, err := q.InsertSessionMessage(ctx, dbq.InsertSessionMessageParams{
			ID: mid, SessionID: e.sessionID, Role: string(assistantRole), Content: stoppedMessage(partial),
		}); err != nil {
			return "", fmt.Errorf("record stopped turn: %w", err)
		}
		eventMessage = mid
		// The owner's next message releases the hold; reports queued behind the turn wait for it.
		if err := q.SetBindingQueueHeld(ctx, dbq.SetBindingQueueHeldParams{SessionID: e.sessionID, QueueHeld: true}); err != nil {
			return "", fmt.Errorf("hold queue: %w", err)
		}
	case e.task != nil:
		reply := artifactText(e.task)
		if e.final == dbstate.DeliveryCompleted {
			reply = replyText(e.task)
		}
		if reply != "" {
			mid := assistantID(e.sessionID, e.task.ID)
			if _, err := q.InsertSessionMessage(ctx, dbq.InsertSessionMessageParams{
				ID: mid, SessionID: e.sessionID, Role: string(assistantRole), Content: reply,
			}); err != nil {
				return "", fmt.Errorf("mirror reply: %w", err)
			}
			eventMessage = mid
		}
	}
	if e.final == dbstate.DeliveryCompleted {
		if err := q.BumpBindingTurns(ctx, e.sessionID); err != nil {
			return "", fmt.Errorf("count turn: %w", err)
		}
	}
	if err := q.RefreshSessionStatus(ctx, e.sessionID); err != nil {
		return "", fmt.Errorf("refresh session status: %w", err)
	}
	return eventMessage, nil
}

// endedEvent is the event every ending publishes last, so a client that is watching sees the turn
// end whichever way it ended.
func endedEvent(userID, sessionID, messageID string) events.Draft {
	return events.Draft{
		UserID: userID, Type: events.TypeSessionMessage,
		Payload: api.EventSessionMessage{
			SessionId: sessionID, MessageId: messageID, Role: api.EventSessionMessageRoleAssistant,
		},
	}
}

// finishFields are the detail, evidence reference and task id a delivery is finished with.
func finishFields(detail string, task *a2a.Task, nativeFailure bool) (det, ref, tid *string) {
	if d := safeDetail(detail); d != "" {
		det = &d
	}
	if task != nil {
		s := string(task.ID)
		tid = &s
		r := "a2a:task/" + s
		if nativeFailure {
			r += "#failed"
		}
		ref = &r
	}
	return det, ref, tid
}

// settle ends the delivery in a final state, in one transaction fenced on the claim.
func (t *turn) settle(
	ctx context.Context, final dbstate.DeliveryState, detail string, task *a2a.Task, nativeFailure bool,
) (reconcile.Outcome, error) {
	det, ref, tid := finishFields(detail, task, nativeFailure)
	var stored string
	err := events.InTxPublish(ctx, t.s.Pool, func(tx pgx.Tx) ([]events.Draft, error) {
		// Sends take this lock before they decide to queue, so a send that is still deciding cannot
		// commit a queued row after this settle has already looked for one to promote.
		if err := db.XactLock(ctx, tx, "mainloop:send:"+t.d.SessionID); err != nil {
			return nil, err
		}
		q := dbq.New(tx)
		id, owner, attempts := t.fence()
		if err := lost(q.FinishDelivery(ctx, dbq.FinishDeliveryParams{
			ID: id, LeaseOwner: owner, Attempts: attempts, State: final, Detail: det, TaskID: tid, EvidenceRef: ref,
		})); err != nil {
			return nil, err
		}
		// Steers never sent into the turn go first: they were recorded before anything queued after them.
		if err := endUnsentSteers(ctx, q, t.c.ID, final); err != nil {
			return nil, err
		}
		if err := q.NotifyEvent(ctx, dbq.NotifyEventParams{Channel: SteerChannel, Payload: t.c.ID}); err != nil {
			return nil, err
		}
		// The turn just ended, so the one-open-turn index has nothing of this session's left in it:
		// admit the oldest message still queued, before refreshing the session's status below sees it.
		promoted, err := promoteNextQueued(ctx, q, t.d.SessionID, t.s.opts().UncertainHold.Seconds())
		if err != nil {
			return nil, err
		}
		msg, err := writeEnded(ctx, q, ended{
			sessionID: t.d.SessionID, userID: t.d.UserID, messageID: t.c.ID, final: final, task: task,
		})
		if err != nil {
			return nil, err
		}
		stored = msg
		if err := t.returnStandingContext(ctx, tx, final, task); err != nil {
			return nil, err
		}
		if err := t.ingestHealth(ctx, tx, task); err != nil {
			return nil, err
		}
		// The turn's transcript is copied by the transcript sweep; this makes the session due now.
		if t.ksid != "" {
			if err := q.NudgeTranscriptSession(ctx, t.ksid); err != nil {
				return nil, err
			}
		}
		if promoted != "" {
			if err := q.NotifyEvent(ctx, dbq.NotifyEventParams{Channel: DeliveryChannel, Payload: promoted}); err != nil {
				return nil, err
			}
		}
		return []events.Draft{endedEvent(t.d.UserID, t.d.SessionID, msg)}, nil
	})
	if err != nil {
		return reconcile.Retry(), err
	}
	t.cur = final
	if final == dbstate.DeliveryFailed {
		// POST /message answered 200 when the message was recorded; this is where the owner's
		// message is known not to have been answered, so say so (the detail is already redacted).
		t.s.log().WarnContext(ctx, "delivery failed", "session_id", t.d.SessionID, "message_id", t.c.ID,
			"native_failure", nativeFailure, "detail", derefStr(det))
	}
	t.s.endProgress(t.d.UserID, t.d.SessionID, t.c.ID, t.d.CreatedAt, stored)
	return reconcile.Recorded(), nil
}

// progressRef names this turn for the live progress tracker.
func (t *turn) progressRef() progress.Ref {
	return progress.Ref{UserID: t.d.UserID, SessionID: t.d.SessionID, MessageID: t.c.ID, Started: t.d.CreatedAt}
}

// endProgress tells the live progress tracker that a turn ended and its outcome is stored. stored is
// the id the session:message event names: a message the turn wrote, or the user message when it wrote none.
func (s *Service) endProgress(userID, sessionID, deliveryID string, started time.Time, stored string) {
	reply := stored
	if stored == deliveryID {
		reply = ""
	}
	s.Progress.End(progress.Ref{UserID: userID, SessionID: sessionID, MessageID: deliveryID, Started: started}, reply)
}

// ingestHealth stores the health observations of the task in hand in the settling transaction.
// They are derived from a task that stays readable in kagent, and the health recovery sweep reads
// any delivery that has no receipt, so a failed ingest must not undo the delivery's terminal state
// (rolling back would put the turn back to delivered, and a health fault would stop sessions from
// finishing). The ingest runs in a savepoint: it commits whole with the delivery, or leaves nothing
// and is left to the sweep. Only an error that breaks the transaction itself is returned.
func (t *turn) ingestHealth(ctx context.Context, tx pgx.Tx, task *a2a.Task) error {
	if t.s.Health == nil || task == nil || t.ksid == "" {
		return nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("health savepoint: %w", err)
	}
	if err := t.s.Health.IngestDelivery(ctx, sp, t.d.SessionID, t.d.ID, t.ksid, t.d.CreatedAt, task); err != nil {
		t.s.log().WarnContext(ctx, "health ingest failed; the recovery sweep will collect it",
			"message_id", t.d.ID, "task_id", string(task.ID), "error", err)
		if rerr := sp.Rollback(ctx); rerr != nil {
			return fmt.Errorf("health savepoint rollback: %w", rerr)
		}
		return nil
	}
	if err := sp.Commit(ctx); err != nil {
		return fmt.Errorf("health savepoint release: %w", err)
	}
	return nil
}

// normState turns TASK_STATE_INPUT_REQUIRED into input_required.
func normState(s a2a.TaskState) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(string(s), "TASK_STATE_")), "-", "_")
}

func isTerminal(s a2a.TaskState) bool {
	switch normState(s) {
	case "completed", "canceled", "failed", "rejected":
		return true
	}
	return false
}

// endsTask reports whether a stream event says the task is over.
func endsTask(ev a2a.Event) bool {
	switch e := ev.(type) {
	case *a2a.Task:
		return isTerminal(e.Status.State)
	case *a2a.TaskStatusUpdateEvent:
		return isTerminal(e.Status.State)
	}
	return false
}

func messageText(m *a2a.Message) string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p != nil {
			b.WriteString(p.Text())
		}
	}
	return strings.TrimSpace(b.String())
}

func statusText(task *a2a.Task) string { return messageText(task.Status.Message) }

// artifactText is the text the agent produced: the artifacts' text in order.
func artifactText(task *a2a.Task) string {
	var parts []string
	for _, a := range task.Artifacts {
		if a == nil {
			continue
		}
		var b strings.Builder
		for _, p := range a.Parts {
			if p != nil {
				b.WriteString(p.Text())
			}
		}
		if s := strings.TrimSpace(b.String()); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

// replyText is a completed task's reply: its artifacts' text, else the last agent message of the
// task's history, else the status message.
func replyText(task *a2a.Task) string {
	if s := artifactText(task); s != "" {
		return s
	}
	for i := len(task.History) - 1; i >= 0; i-- {
		if m := task.History[i]; m != nil && m.Role == a2a.MessageRoleAgent {
			if s := messageText(m); s != "" {
				return s
			}
		}
	}
	return statusText(task)
}

// mcpCredentials publishes the MCP credential of the delivery's binding when its role and grant
// call for one (the main thread; workspace sessions get theirs from the workspace service). A
// binding with none, or a process with no credential service, creates a Session without MCP.
// mcpOriginOf is origin when creds carry the MCP credential, which authorizes the runtime's
// download of the dotfiles bundle, and empty otherwise.
func mcpOriginOf(creds []*kagentapi.SessionCredential, origin string) string {
	if len(creds) == 0 {
		return ""
	}
	return origin
}

func (t *turn) mcpCredentials(ctx context.Context) ([]*kagentapi.SessionCredential, error) {
	if !agentauth.ValidPair(dbstate.BindingRole(t.d.BindingRole), dbstate.MCPGrantKind(t.d.BindingGrant)) {
		return nil, nil
	}
	return t.s.Credentials.SessionCredentialsFor(ctx, t.d.SessionID, derefStr(t.d.CredentialIdentity), t.s.MCPOrigin)
}

// createRejectedBeforeReservation reports a create that kagent refused before it reserved the
// request id: the Agent has no prepared revision (FAILED_PRECONDITION) or the request failed
// validation (INVALID_ARGUMENT). In the fork, CreateSession replays a known request id first, then
// resolves the Agent, its runtime and the workspace and credential checks inside the transaction
// that inserts the Session, and reserves the id only in that same insert, so these rejections roll
// back with nothing stored. A refusal that its request id belongs to a deleted Session is the other
// FAILED_PRECONDITION; see createHitDeleted.
func createRejectedBeforeReservation(e *kagent.SessionError) bool {
	// Only a status kagent sent counts: connect synthesizes InvalidArgument for a reply it cannot
	// decode, and then the create may have committed.
	if !e.Wire {
		return false
	}
	return e.Code == connect.CodeInvalidArgument || (e.Code == connect.CodeFailedPrecondition && !createHitDeleted(e))
}

// createProvenAbsent reports a create answer that proves no live Session holds the request id: it
// was deleted, or it was never reserved.
func createProvenAbsent(e *kagent.SessionError) bool {
	return createHitDeleted(e) || createRejectedBeforeReservation(e)
}
