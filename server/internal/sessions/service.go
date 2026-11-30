// Package sessions is the main thread and its delivery ledger.
//
// A message to a native session is written once, as a user message and a delivery row in state
// recorded (or queued, while another turn is open), in one transaction. A reconcile loop then sends
// a recorded message to kagent, follows the task and settles the row (see deliver.go). The ledger's
// states are explicit:
//
//	queued     written while another turn was open; waiting its turn, not yet admitted
//	recorded   admitted; nothing has been sent
//	sending    the claimer is calling kagent; the outcome is not known yet
//	delivered  a task exists for the message; the turn is running
//	completed  the task finished and its reply is mirrored (final)
//	failed     not sent, rejected, or the task failed (final)
//	cancelled  the turn was stopped (final)
//	uncertain  the send may or may not have reached kagent; resolved by looking the message up
//
// A session has at most one open turn (recorded, sending or delivered), enforced by a partial
// unique index; queued is deliberately excluded from it, so many messages may wait behind the open
// one. Whenever a turn ends (settles in deliver.go, or is stopped in control.go), the oldest queued
// message of that session, if any, is admitted (moved to recorded) in the same transaction: the
// index has nothing left of the session's to conflict with. A message is retried only when kagent
// says it was not accepted, with the same message id (the kagent client does that). Every other
// doubt becomes uncertain and is settled by GetTask or ListTasks, never by sending again.
package sessions

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/dotfiles"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/progress"
	"github.com/oldsj/mainloop/server/internal/providers"
	"github.com/oldsj/mainloop/server/internal/sessionfiles"
	kagentapi "github.com/oldsj/mainloop/server/third_party/kagentproto/kagent/api/v1"
)

// DeliveryChannel is the notification channel that wakes the delivery loop.
const DeliveryChannel = "mainloop_deliveries"

// MaxMessageRunes bounds one chat message.
const MaxMessageRunes = 100_000

// MaxImageBytes bounds one pasted image: Anthropic's Messages API rejects a base64 image source
// over 5MB.
const MaxImageBytes = 5 << 20

// MaxImagesPerMessage bounds how many images one message carries: Anthropic's Messages API
// accepts at most 20 images in one request.
const MaxImagesPerMessage = 20

// allowedImageMediaTypes are the formats the paste UI accepts, the same set Anthropic's Messages
// API accepts for image content blocks.
var allowedImageMediaTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true,
}

// AllowedImageMediaType reports whether mediaType is one the main chat accepts for a pasted image.
func AllowedImageMediaType(mediaType string) bool {
	return allowedImageMediaTypes[mediaType]
}

// Errors the API maps to the contract's statuses.
var (
	// ErrNotFound is a conversation that is not the owner's.
	ErrNotFound = errors.New("sessions: conversation not found")
	// ErrBusy is a send while the session has an open turn.
	ErrBusy = errors.New("sessions: a turn is already in progress")
	// ErrInvalid is a message that cannot be sent.
	ErrInvalid = errors.New("sessions: invalid message")
	// ErrConflict is a request the session's state does not allow: no agent binding, ended or
	// archived, or not stoppable. The wrapping text is shown to the caller.
	ErrConflict = errors.New("sessions: conflict")
)

// Stable codes of a refused main-thread provider switch (see CodedHTTPError in the contract).
const (
	codeBusy             = "busy"
	codePending          = "pending"
	codeUnconfirmed      = "unconfirmed"
	codeUnresolved       = "unresolved"
	codeAgentUnavailable = "agent_unavailable"
)

// codedConflict is an ErrConflict that also carries a stable machine code.
type codedConflict struct {
	code, msg string
}

func (e *codedConflict) Error() string { return ErrConflict.Error() + ": " + e.msg }
func (e *codedConflict) Unwrap() error { return ErrConflict }

// conflictCode is conflict with a stable code.
func conflictCode(code, format string, args ...any) error {
	return &codedConflict{code: code, msg: fmt.Sprintf(format, args...)}
}

// conflict is an ErrConflict with the reason shown to the caller.
func conflict(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrConflict, fmt.Sprintf(format, args...))
}

var errTaskSessionStopped = conflict("This task attempt has stopped; start a new one.")

// checkTaskSendFence reads the durable stop intent, including old attempts. Session activity can
// become completed without reopening the attempt's authority to send.
func checkTaskSendFence(ctx context.Context, q *dbq.Queries, sessionID string) error {
	state, err := q.LockSessionTaskAttempt(ctx, &sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // standalone and adopted scheduled sessions have no task attempt
	}
	if err != nil {
		return fmt.Errorf("check task session send fence: %w", err)
	}
	if state != "none" {
		return errTaskSessionStopped
	}
	return nil
}

// reason is the text of an error that wraps sentinel, without the sentinel.
func reason(err, sentinel error) string {
	return strings.TrimPrefix(err.Error(), sentinel.Error()+": ")
}

// DotfilesPinner chooses, once per create request, the agent dotfiles a native Session is created
// with (see [dotfiles.Exports.Pin]).
type DotfilesPinner interface {
	// mcpOrigin is the origin of the MCP credential the create carries, or empty when it carries
	// none; the pin's Request is what the create sends.
	Pin(ctx context.Context, sessionID, requestID, mcpOrigin string) (dotfiles.Pinned, error)
	// Head is the session's source now and the commit its ref names, for the "dotfiles changed"
	// hint; it may reuse a recent resolve.
	Head(ctx context.Context, sessionID string) (dotfiles.Head, error)
}

// Kagent is the part of the kagent client the sessions use.
type Kagent interface {
	CreateSession(ctx context.Context, req *kagentapi.CreateSessionRequest) (*kagentapi.Session, error)
	GetSession(ctx context.Context, id string) (*kagentapi.Session, error)
	// ObserveSession is GetSession for display: a Session without a confirmed context is returned.
	ObserveSession(ctx context.Context, id string) (*kagentapi.Session, error)
	DeleteSession(ctx context.Context, id string) (*kagentapi.Session, error)
	ForceDeleteSession(ctx context.Context, id string) (*kagentapi.Session, error)
	// RevertSession recovers a Session whose runtime crashed; see [kagent.Client.RevertSession].
	RevertSession(ctx context.Context, id string) (*kagentapi.Session, error)
	UpdateSessionDotfiles(ctx context.Context, id string, dotfiles *kagentapi.Dotfiles, previousDigest string) (*kagentapi.Session, error)
	GetAgent(ctx context.Context, ref kagent.AgentRef) (*kagentapi.Agent, error)
	SendMessage(ctx context.Context, agent kagent.AgentRef, p kagent.SendParams) iter.Seq2[a2a.Event, error]
	GetTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*a2a.Task, error)
	ListTasks(ctx context.Context, agent kagent.AgentRef, contextID string) ([]*a2a.Task, error)
	FindTaskForMessage(ctx context.Context, agent kagent.AgentRef, contextID, messageID string) (*a2a.Task, bool, error)
	SubscribeToTask(ctx context.Context, agent kagent.AgentRef, taskID string) iter.Seq2[a2a.Event, error]
	CancelTask(ctx context.Context, agent kagent.AgentRef, taskID string) (*a2a.Task, error)

	CreateCheckpoint(ctx context.Context, req *kagentapi.CreateCheckpointRequest) (*kagentapi.Checkpoint, error)
	GetCheckpoint(ctx context.Context, id string) (*kagentapi.Checkpoint, error)
	ListCheckpoints(ctx context.Context, sessionID string) ([]*kagentapi.Checkpoint, error)
	DeleteCheckpoint(ctx context.Context, id string) error
	ForkSession(ctx context.Context, req *kagentapi.ForkSessionRequest) (*kagentapi.Session, error)
}

// HealthSink stores a finished delivery's health observations in the transaction that ends the
// delivery. *health.Service satisfies it.
type HealthSink interface {
	IngestDelivery(
		ctx context.Context, tx pgx.Tx, sessionID, deliveryID, runtimeSessionID string, createdAt time.Time, task *a2a.Task,
	) error
}

// Waker makes a workspace's runtime ready for a message: it waits for an open suspend to finish and
// resumes the workspace if it is suspended. *workspaces.Service satisfies it. A nil Waker leaves a
// suspended Session to the delivery loop's own resume.
type Waker interface {
	Wake(ctx context.Context, workspaceID string) error
}

// Options tunes the ledger. Zero values take the defaults.
type Options struct {
	// LiveAgents names the Agents that run the Agent SDK runner (see config.Sessions.LiveAgents).
	LiveAgents []string
	// SteerAgents names the Agents that take a message into a running turn (see
	// config.Sessions.SteerAgents).
	SteerAgents []string
	// MainAlwaysWarm keeps the main thread's runtime awake (see config.Sessions.MainAlwaysWarm).
	MainAlwaysWarm bool
	// UncertainHold keeps an unresolved delivery blocking new sends, and after it a message that
	// no task shows is failed.
	UncertainHold time.Duration
	// UncertainRecheck is the delay between lookups of an unresolved delivery.
	UncertainRecheck time.Duration
	// FollowPoll is the delay before a running task is read again.
	FollowPoll time.Duration
	// ParkedMax caps the growing delay between reads of a parked task.
	ParkedMax time.Duration
	// ReadyWait bounds the wait for a kagent Session to become ready.
	ReadyWait time.Duration
	// Concurrency is how many deliveries are handled at once.
	Concurrency int
	// EnsureEvery is the period of the main-session sweep.
	EnsureEvery time.Duration
	// ResolveEvery is the period of the sweep that settles unresolved Session creates.
	ResolveEvery time.Duration
	// Lease is the delivery claim lease.
	Lease time.Duration
	// CarryOverMessages is how many recent completed messages the first message to a new main
	// Session carries. The zero value carries none; OptionsFrom sets the configured default.
	CarryOverMessages int
	// StallAfter is how long a delivered turn may show no task event before it reads as stalled.
	StallAfter time.Duration
	// StallToolAfter replaces StallAfter while the last event left a tool call running.
	StallToolAfter time.Duration
	// StallEvery is the period of the stall sweep.
	StallEvery time.Duration
	// ActivityWriteEvery is the shortest time between two writes of a turn's activity time; a change
	// of what the turn is doing, or the end of a stall, is written at once.
	ActivityWriteEvery time.Duration
	// CapacityRecheck is the delay before a send kagent did not accept is tried again while its
	// task waits for runtime capacity (see turn.awaitRuntimeCapacity).
	CapacityRecheck time.Duration
	// CapacityWait bounds the wait of a new session for its first runtime, and of a send kagent says
	// found no worker with room (see turn.awaitRuntimeCapacity).
	CapacityWait time.Duration
}

// OptionsFrom reads the settings.
func OptionsFrom(c config.Sessions) Options {
	return Options{
		CarryOverMessages: c.CarryOverMessages,
		UncertainHold:     c.UncertainHold.Duration(),
		UncertainRecheck:  c.UncertainRecheck.Duration(),
		FollowPoll:        c.FollowPoll.Duration(),
		ParkedMax:         c.ParkedMax.Duration(),
		ReadyWait:         c.ReadyWait.Duration(),
		Concurrency:       c.DeliveryConcurrency,
		EnsureEvery:       c.EnsureEvery.Duration(),
		StallAfter:        c.StallAfter.Duration(),
		StallToolAfter:    c.StallToolAfter.Duration(),
		CapacityWait:      c.CapacityWait.Duration(),
		LiveAgents:        c.LiveAgents,
		SteerAgents:       c.SteerAgents,
		MainAlwaysWarm:    c.MainAlwaysWarm,
	}
}

func (o Options) withDefaults() Options {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.UncertainHold, 30*time.Minute)
	def(&o.UncertainRecheck, 30*time.Second)
	def(&o.FollowPoll, 2*time.Second)
	def(&o.ParkedMax, 5*time.Minute)
	def(&o.ReadyWait, time.Minute)
	def(&o.EnsureEvery, time.Minute)
	def(&o.ResolveEvery, 5*time.Minute)
	def(&o.Lease, 30*time.Second)
	def(&o.StallAfter, 25*time.Minute)
	def(&o.StallToolAfter, time.Hour)
	if o.StallToolAfter < o.StallAfter {
		o.StallToolAfter = o.StallAfter
	}
	def(&o.StallEvery, 30*time.Second)
	def(&o.ActivityWriteEvery, 30*time.Second)
	def(&o.CapacityRecheck, 15*time.Second)
	def(&o.CapacityWait, 12*time.Minute)
	if o.Concurrency <= 0 {
		o.Concurrency = 16
	}
	return o
}

// Service owns the main thread and the delivery ledger.
type Service struct {
	Pool *pgxpool.Pool
	// Kagent may be nil in a process that only serves reads: sends then stay recorded.
	Kagent  Kagent
	OwnerID string
	// Agent is the kagent Agent that runs a main session that has no Agent of its own: the Claude
	// main Agent. A switch pins the Agent of the target provider on the binding.
	Agent kagent.AgentRef
	// MainProvider is the provider a main thread starts with, claude or codex. An existing main
	// keeps its own selection.
	MainProvider string
	// MainCodexAgent is the Agent a Codex main thread runs on, used when there is no registry.
	MainCodexAgent kagent.AgentRef
	// AfterIntent is a test seam: it runs after a main switch intent commits and before the create;
	// an error it returns ends the request there, as a crash would.
	AfterIntent func(ctx context.Context) error
	// AfterSuspend is a test seam: it runs after a switch confirmed the old native Session idle and before
	// the intent commits; an error it returns ends the request there, as a crash would.
	AfterSuspend func(ctx context.Context) error
	// Providers resolves a session's Agent from its binding, and a new session's provider.
	Providers *providers.Registry
	// ActorAtespace is the Substrate atespace Sessions' Actors run in, for naming a sleeping
	// Session's Actor (see liveactor.Of).
	ActorAtespace string
	// Waker, when set, admits a send to a workspace session (it refuses a workspace being deleted)
	// and records the use.
	Waker Waker
	// Credentials publishes the MCP credential of a binding that needs one before its kagent Session
	// is created, and revokes it when the session ends. Nil creates sessions without MCP tools.
	Credentials *agentauth.Credentials
	// MCPOrigin is where those credentials are valid: the MCP Service's in-cluster URL.
	MCPOrigin string
	// Dotfiles pins the agent dotfiles of each native Session before it is created. Nil pins none.
	Dotfiles DotfilesPinner
	// Health, when set, stores a finished turn's health observations in the transaction that ends it.
	// The health recovery sweep collects whatever this misses, so nil only costs a later read.
	Health HealthSink
	// Progress shows a running turn's reply and tool calls live. Nil shows none.
	Progress *progress.Tracker
	Log      *slog.Logger
	Opts     Options
	// Now is the clock of the stall watch (activity times and the stall sweep). Nil is time.Now.
	Now func() time.Time
}

func (s *Service) opts() Options { return s.Opts.withDefaults() }

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Main is the owner's main session.
type Main struct {
	SessionID       string
	Kind            string
	Role            dbstate.BindingRole
	ParentSessionID *string
	TopicID         *string
	KagentSessionID *string
	Model           *string
	Turns           int
}

func mainFrom(r dbq.GetMainBindingRow) Main {
	return Main{
		SessionID: r.SessionID, Kind: r.Kind, Role: r.Role, ParentSessionID: r.ParentSessionID,
		TopicID: r.TopicID, KagentSessionID: r.KagentSessionID, Model: r.Model, Turns: int(r.Turns),
	}
}

// mainActive reports whether the main binding still has coordination authority: it is a
// coordination grant on a session that has not ended or been archived. A main that lost it is
// replaced.
func mainActive(r dbq.GetMainBindingRow) bool {
	return r.MCPGrantKind == dbstate.GrantCoordination && !endedStatus(r.SessionStatus) &&
		r.SessionStatus != dbstate.SessionCompleted
}

// ensureMain returns the owner's main session, creating it (database rows only) if it is missing.
// A main whose binding no longer has active coordination authority is replaced: its owner slot is
// released and its credential revoked in the transaction that creates the replacement. The
// advisory lock makes concurrent first calls share one; the unique index backs it up.
func (s *Service) ensureMain(ctx context.Context, tx pgx.Tx) (dbq.GetMainBindingRow, error) {
	q := dbq.New(tx)
	row, err := q.GetMainBinding(ctx, s.OwnerID)
	if err == nil && mainActive(row) {
		return row, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return row, fmt.Errorf("get main session: %w", err)
	}
	if err := db.XactLock(ctx, tx, "mainloop:ensure-main:"+s.OwnerID); err != nil {
		return row, err
	}
	row, err = q.GetMainBinding(ctx, s.OwnerID)
	if err == nil && mainActive(row) {
		return row, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return row, fmt.Errorf("get main session: %w", err)
	}
	if err == nil {
		// The old binding keeps its row, history and Session. It stops owning the slot and
		// authenticating in the same transaction that creates its replacement.
		if _, err := agentauth.RevokeInTx(ctx, q, row.SessionID); err != nil {
			return row, fmt.Errorf("revoke the released main's credential: %w", err)
		}
		if _, err := q.ReleaseMainBinding(ctx, row.SessionID); err != nil {
			return row, fmt.Errorf("release the main session: %w", err)
		}
	}
	id := uuid.NewString()
	if _, err := q.CreateSession(ctx, dbq.CreateSessionParams{
		ID: id, UserID: s.OwnerID, Title: "Main thread", Description: "Native main thread",
		BaseBranch: "main",
	}); err != nil {
		return row, fmt.Errorf("create main session: %w", err)
	}
	if _, err := q.SetSessionStatus(ctx, dbq.SetSessionStatusParams{ID: id, Status: dbstate.SessionIdle}); err != nil {
		return row, fmt.Errorf("create main session: %w", err)
	}
	if _, err := q.CreateMainBinding(ctx, dbq.CreateMainBindingParams{
		SessionID: id, Kind: s.mainProvider(),
	}); err != nil {
		return row, fmt.Errorf("create main binding: %w", err)
	}
	return q.GetMainBinding(ctx, s.OwnerID)
}

// EnsureMain creates the main session if it does not exist yet and returns it. The sweep calls
// it; GET /main-thread never does.
func (s *Service) EnsureMain(ctx context.Context) (Main, error) {
	var m Main
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row, err := s.ensureMain(ctx, tx)
		m = mainFrom(row)
		return err
	})
	return m, err
}

// Sent is what a send returns.
type Sent struct {
	ConversationID string
	MessageID      string
	// Queued is whether the message was recorded as queued, behind an open turn, instead of
	// admitted at once.
	Queued bool
	// Steered is whether the message was recorded to join the running turn (see SendOptions.Steer).
	Steered bool
}

// SendOptions are the choices of one send to a session.
type SendOptions struct {
	// Steer asks for the message to join the session's running turn at its next tool boundary, as a
	// message typed while Claude Code works does, instead of queueing behind it. It joins only when
	// the session's Agent takes steers, a turn is running a task, and the text is not a slash command;
	// otherwise it is an ordinary message. A steer that cannot join after all (the turn ends first, or
	// kagent refuses it) becomes the session's next turn, once.
	Steer bool
	// FileIDs are uploads (UploadFile) the message claims, in order. A message with files is never a
	// steer: a steer carries text only.
	FileIDs []string
	// ImageIDs are uploads (UploadSessionImage) the message claims, in order. A message with images
	// is never a steer either.
	ImageIDs []string
}

// recorded is how record wrote a message.
type recorded struct{ queued, steered bool }

// checkTextOrAttachments trims and validates a message and its id. The text may be empty only when
// the message carries an image or a file: a pasted image needs no caption, as Claude.ai and Claude
// Code allow, and a file may speak for itself.
func checkTextOrAttachments(messageID, text string, imageCount, fileCount int) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" && imageCount == 0 && fileCount == 0 {
		return "", fmt.Errorf("%w: the message is empty", ErrInvalid)
	}
	if imageCount > MaxImagesPerMessage {
		return "", fmt.Errorf("%w: too many images", ErrInvalid)
	}
	if fileCount > sessionfiles.MaxPerMessage {
		return "", fmt.Errorf("%w: too many files", ErrInvalid)
	}
	if utf8.RuneCountInString(text) > MaxMessageRunes {
		return "", fmt.Errorf("%w: the message is too long", ErrInvalid)
	}
	if _, err := uuid.Parse(messageID); err != nil {
		return "", fmt.Errorf("%w: the message id is not a UUID", ErrInvalid)
	}
	return text, nil
}

// Source is who wrote a message. The owner's own messages are SourceUser; SourceMainloop marks the ones
// Mainloop writes on the owner's behalf: a delegated brief, or a task report sent to a supervisor. The
// values are the contract's Message.source and what deliveries.source allows.
type Source string

const (
	SourceUser     Source = "user"
	SourceMainloop Source = "mainloop"
)

// record writes a message from source and its delivery for a session, in tx, and reports whether it
// was queued behind an open turn rather than admitted at once. It is idempotent per message id: an
// id that is already recorded for the session changes nothing and reports the state it is actually
// in. The caller has checked that the session exists and may take a message.
func (s *Service) record(ctx context.Context, tx pgx.Tx, source Source, sessionID, messageID, text string, steer bool) (recorded, error) {
	q := dbq.New(tx)
	// One send at a time per session, so the open-turn check below cannot race another send.
	if err := db.XactLock(ctx, tx, "mainloop:send:"+sessionID); err != nil {
		return recorded{}, err
	}
	if err := checkTaskSendFence(ctx, q, sessionID); err != nil {
		return recorded{}, err
	}
	if err := checkMainReady(ctx, q, sessionID); err != nil {
		return recorded{}, err
	}
	// A converted steer has a delivery under the same id, so the delivery is looked for first.
	if d, err := q.GetDelivery(ctx, messageID); err == nil {
		if d.SessionID != sessionID {
			return recorded{}, fmt.Errorf("%w: the message id belongs to another conversation", ErrInvalid)
		}
		return recorded{queued: d.State == dbstate.DeliveryQueued}, nil // already recorded
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return recorded{}, fmt.Errorf("get delivery: %w", err)
	}
	if st, err := q.GetSteer(ctx, messageID); err == nil {
		if st.SessionID != sessionID {
			return recorded{}, fmt.Errorf("%w: the message id belongs to another conversation", ErrInvalid)
		}
		return recorded{steered: true}, nil // already recorded
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return recorded{}, fmt.Errorf("get steer: %w", err)
	}
	if steer {
		ok, err := s.recordSteer(ctx, q, source, sessionID, messageID, text)
		if err != nil || ok {
			return recorded{steered: ok}, err
		}
	}
	hold := s.opts().UncertainHold.Seconds()
	busy := false
	if _, err := q.GetBlockingDelivery(ctx, dbq.GetBlockingDeliveryParams{
		SessionID: sessionID, HoldSeconds: hold,
	}); err == nil {
		busy = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return recorded{}, fmt.Errorf("check open turn: %w", err)
	}
	hasQueued, err := q.HasQueuedDelivery(ctx, sessionID)
	if err != nil {
		return recorded{}, fmt.Errorf("check queued backlog: %w", err)
	}
	if !busy && hasQueued {
		// The turn that blocked the backlog has ended or gone past its hold, but nothing released
		// it yet: release the oldest queued message now, under the same lock, before this one takes
		// a place behind it.
		promoted, err := promoteNextQueued(ctx, q, sessionID, hold)
		if err != nil {
			return recorded{}, fmt.Errorf("promote queued delivery: %w", err)
		}
		if promoted != "" {
			if err := q.NotifyEvent(ctx, dbq.NotifyEventParams{Channel: DeliveryChannel, Payload: promoted}); err != nil {
				return recorded{}, fmt.Errorf("notify promoted delivery: %w", err)
			}
		}
	}
	// A message behind an existing backlog queues FIFO, even once the turn that first blocked it is
	// no longer open: whatever was promoted above now holds the slot ahead of this one.
	busy = busy || hasQueued
	if n, err := q.InsertSessionMessage(ctx, dbq.InsertSessionMessageParams{
		ID: messageID, SessionID: sessionID, Role: string(userRole), Content: text,
	}); err != nil {
		return recorded{}, fmt.Errorf("record message: %w", err)
	} else if n == 0 {
		// No delivery has this id, so the row is some other message: ids are global.
		return recorded{}, fmt.Errorf("%w: the message id is already used", ErrInvalid)
	}
	if busy {
		// Durably queued, behind the open turn: deliveries_one_open excludes this state, so the
		// insert cannot conflict with it. The reconcile loop never claims a queued row; whoever ends
		// the open turn admits this one, in the order it arrived.
		if _, err := q.InsertQueuedDelivery(ctx, dbq.InsertQueuedDeliveryParams{
			ID: messageID, SessionID: sessionID, Source: string(source),
		}); err != nil {
			return recorded{}, fmt.Errorf("record queued delivery: %w", err)
		}
	} else if _, err := q.InsertDelivery(ctx, dbq.InsertDeliveryParams{
		ID: messageID, SessionID: sessionID, Source: string(source),
	}); err != nil {
		return recorded{}, fmt.Errorf("record delivery: %w", err)
	}
	// The owner's next message releases the hold a stop left on the queue.
	if err := q.SetBindingQueueHeld(ctx, dbq.SetBindingQueueHeldParams{SessionID: sessionID, QueueHeld: false}); err != nil {
		return recorded{}, fmt.Errorf("release queue hold: %w", err)
	}
	if err := q.RefreshSessionStatus(ctx, sessionID); err != nil {
		return recorded{}, fmt.Errorf("refresh session status: %w", err)
	}
	if busy {
		return recorded{queued: true}, nil
	}
	// Delivered to listeners when the transaction commits.
	return recorded{}, q.NotifyEvent(ctx, dbq.NotifyEventParams{Channel: DeliveryChannel, Payload: messageID})
}

// promoteNextQueued admits the oldest message still queued for the session, if any, once nothing
// blocks it any more: no open turn, and no uncertain one still inside holdSeconds. It returns the
// promoted delivery's id, or "" when nothing was queued or the slot is still held; the caller
// notifies DeliveryChannel so the reconcile loop picks it up at once. The caller holds
// mainloop:send:<session> for the duration, serializing this with every other admission and
// promotion of the session.
func promoteNextQueued(ctx context.Context, q *dbq.Queries, sessionID string, holdSeconds float64) (string, error) {
	id, err := q.PromoteNextQueuedDelivery(ctx, dbq.PromoteNextQueuedDeliveryParams{
		SessionID: sessionID, HoldSeconds: holdSeconds,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// busyOrErr maps the database's one-open-turn index to ErrBusy.
// AsBusy is ErrBusy for an error that a transaction around [Service.SendInTx] returned because a
// concurrent send recorded the session's open turn first, and err otherwise.
func AsBusy(err error) error { return busyOrErr(err) }

func busyOrErr(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "deliveries_one_open" {
		return ErrBusy
	}
	return err
}

// Send records one user message for the main session and queues its delivery. It is idempotent
// per message id: sending the same id again returns the first result and changes nothing, so a
// client or caller that is unsure whether a request landed may repeat it. conversationID, when
// set, must be the main session's.
//
// It touches only the database. The delivery loop makes the kagent calls.
func (s *Service) Send(ctx context.Context, messageID, conversationID, text string) (Sent, error) {
	return s.sendAs(ctx, SourceUser, messageID, conversationID, text, Attachments{})
}

// SendAs is Send for a message from source (SourceUser or SourceMainloop).
func (s *Service) SendAs(ctx context.Context, source Source, messageID, conversationID, text string) (Sent, error) {
	return s.sendAs(ctx, source, messageID, conversationID, text, Attachments{})
}

// Attachments are the uploads a message claims: images pasted into the main chat (UploadImage) and
// files (UploadFile), both still unclaimed.
type Attachments struct {
	ImageIDs []string
	FileIDs  []string
}

// SendWithAttachments is Send for a message that also claims uploads. The main chat is the only
// caller: a worker session's send claims files through SendOptions.FileIDs.
func (s *Service) SendWithAttachments(ctx context.Context, messageID, conversationID, text string, a Attachments) (Sent, error) {
	return s.sendAs(ctx, SourceUser, messageID, conversationID, text, a)
}

// SendWithImages is Send for a message that also attaches images already uploaded with
// UploadImage (still unclaimed).
func (s *Service) SendWithImages(ctx context.Context, messageID, conversationID, text string, imageIDs []string) (Sent, error) {
	return s.sendAs(ctx, SourceUser, messageID, conversationID, text, Attachments{ImageIDs: imageIDs})
}

// SendAsWithImages is SendAs with chat images already stored for this conversation (unclaimed)
// attached to the message, the way the owner's own pasted images are: a task report delivers the
// screenshots it shows the owner this way.
func (s *Service) SendAsWithImages(ctx context.Context, source Source, messageID, conversationID, text string, imageIDs []string) (Sent, error) {
	return s.sendAs(ctx, source, messageID, conversationID, text, Attachments{ImageIDs: imageIDs})
}

// sendAs is the shared body of Send and its variants.
func (s *Service) sendAs(
	ctx context.Context, source Source, messageID, conversationID, text string, a Attachments,
) (Sent, error) {
	text, err := checkTextOrAttachments(messageID, text, len(a.ImageIDs), len(a.FileIDs))
	if err != nil {
		return Sent{}, err
	}
	var out Sent
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		main, err := s.ensureMain(ctx, tx)
		if err != nil {
			return err
		}
		if conversationID != "" && conversationID != main.SessionID {
			return ErrNotFound
		}
		out = Sent{ConversationID: main.SessionID, MessageID: messageID}
		r, err := s.record(ctx, tx, source, main.SessionID, messageID, text, false)
		out.Queued = r.queued
		if err != nil {
			return err
		}
		if err := attachImages(ctx, tx, main.SessionID, messageID, a.ImageIDs); err != nil {
			return err
		}
		return attachFiles(ctx, tx, main.SessionID, messageID, a.FileIDs)
	})
	if err = busyOrErr(err); err != nil {
		return Sent{}, err
	}
	return out, nil
}

// attachImages claims image uploads for a message in the caller's transaction. An id that is
// unknown, another session's, or claimed by another message refuses the whole send.
func attachImages(ctx context.Context, tx pgx.Tx, sessionID, messageID string, imageIDs []string) error {
	if len(imageIDs) == 0 {
		return nil
	}
	attached, err := dbq.New(tx).AttachMessageImages(ctx, dbq.AttachMessageImagesParams{
		MessageID: messageID, Ids: imageIDs, SessionID: sessionID,
	})
	if err != nil {
		return fmt.Errorf("attach images: %w", err)
	}
	if len(attached) != len(imageIDs) {
		return fmt.Errorf("%w: an attached image was not found", ErrInvalid)
	}
	return nil
}

// attachFiles claims uploads for a message in the caller's transaction. An id that is unknown,
// another session's, or claimed by another message refuses the whole send.
func attachFiles(ctx context.Context, tx pgx.Tx, sessionID, messageID string, fileIDs []string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	attached, err := dbq.New(tx).AttachMessageFiles(ctx, dbq.AttachMessageFilesParams{
		MessageID: messageID, Ids: fileIDs, SessionID: sessionID,
	})
	if err != nil {
		return fmt.Errorf("attach files: %w", err)
	}
	if len(attached) != len(fileIDs) {
		return fmt.Errorf("%w: an attached file was not found", ErrInvalid)
	}
	return nil
}

// UploadFile stores a file the owner attaches to a session's next message, for a later send to
// claim with its id. The main session is a session like any other here.
func (s *Service) UploadFile(ctx context.Context, sessionID, name, mediaType string, data []byte) (sessionfiles.Ref, error) {
	ref, err := sessionfiles.Upload(ctx, s.Pool, s.OwnerID, sessionID, name, mediaType, data)
	switch {
	case errors.Is(err, sessionfiles.ErrNotFound):
		return sessionfiles.Ref{}, ErrNotFound
	case errors.Is(err, sessionfiles.ErrInvalid):
		return sessionfiles.Ref{}, fmt.Errorf("%w: %s", ErrInvalid, strings.TrimPrefix(err.Error(), sessionfiles.ErrInvalid.Error()+": "))
	}
	return ref, err
}

// ImageRef is an uploaded image, not yet attached to a message.
type ImageRef struct {
	ID        string
	MediaType string
	SizeBytes int
}

// MaxUnclaimedImages bounds a session's image uploads that no message has claimed yet; an upload
// nobody claims within a day is deleted the next time that session uploads one.
const MaxUnclaimedImages = 2 * MaxImagesPerMessage

// UploadImage stores a pasted image, scoped to the main session, for a later SendWithImages to
// attach to the message it is sent with. It creates the main session on first use, like Send.
func (s *Service) UploadImage(ctx context.Context, mediaType string, data []byte) (ImageRef, error) {
	return s.uploadImage(ctx, "", mediaType, data)
}

// UploadSessionImage stores a pasted image for a session of the owner's, the main session
// included, for a later send to the session (SendOptions.ImageIDs) to claim.
func (s *Service) UploadSessionImage(ctx context.Context, sessionID, mediaType string, data []byte) (ImageRef, error) {
	return s.uploadImage(ctx, sessionID, mediaType, data)
}

// uploadImage stores an image for sessionID, or for the main session (created if need be) when it
// is empty.
func (s *Service) uploadImage(ctx context.Context, sessionID, mediaType string, data []byte) (ImageRef, error) {
	if !AllowedImageMediaType(mediaType) {
		return ImageRef{}, fmt.Errorf("%w: unsupported image format", ErrInvalid)
	}
	if len(data) == 0 {
		return ImageRef{}, fmt.Errorf("%w: the image is empty", ErrInvalid)
	}
	if len(data) > MaxImageBytes {
		return ImageRef{}, fmt.Errorf("%w: the image is too large", ErrInvalid)
	}
	ref := ImageRef{MediaType: mediaType, SizeBytes: len(data)}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbq.New(tx)
		if sessionID == "" {
			main, err := s.ensureMain(ctx, tx)
			if err != nil {
				return err
			}
			sessionID = main.SessionID
		} else if sess, err := q.GetSession(ctx, sessionID); errors.Is(err, pgx.ErrNoRows) || (err == nil && sess.UserID != s.OwnerID) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		// Uploads to one session are serialised, so the count below is the one this insert adds to.
		if err := db.XactLock(ctx, tx, "mainloop:upload-image:"+sessionID); err != nil {
			return err
		}
		if err := q.DeleteStaleUnclaimedImages(ctx, sessionID); err != nil {
			return err
		}
		n, err := q.CountUnclaimedImages(ctx, sessionID)
		if err != nil {
			return err
		}
		if n >= MaxUnclaimedImages {
			return fmt.Errorf("%w: too many images are waiting to be sent; send a message with them, or wait a day", ErrInvalid)
		}
		ref.ID = uuid.NewString()
		return q.InsertMessageImage(ctx, dbq.InsertMessageImageParams{
			ID: ref.ID, SessionID: sessionID, MediaType: mediaType, Data: data,
			SizeBytes: int32(len(data)), //nolint:gosec // bounded by MaxImageBytes above
		})
	})
	if err != nil {
		return ImageRef{}, err
	}
	return ref, nil
}

// endedStatus is a status after which a session takes no more messages.
func endedStatus(st dbstate.SessionStatus) bool {
	return st == dbstate.SessionCancelled || st == dbstate.SessionFailed
}

// SendTo records one user message for a session of the owner and queues its delivery, like Send.
// The session must have a native binding, must not have ended or been archived, and must have no
// open turn or stop request on its task attempt.
func (s *Service) SendTo(ctx context.Context, sessionID, messageID, text string) (Sent, error) {
	return s.SendToAs(ctx, SourceUser, sessionID, messageID, text)
}

// SendToAs is SendTo for a message from source (SourceUser or SourceMainloop).
func (s *Service) SendToAs(ctx context.Context, source Source, sessionID, messageID, text string) (Sent, error) {
	return s.SendToWith(ctx, source, sessionID, messageID, text, SendOptions{})
}

// SendToWith is SendToAs with the send's options.
func (s *Service) SendToWith(ctx context.Context, source Source, sessionID, messageID, text string, o SendOptions) (Sent, error) {
	var out Sent
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = s.SendInTx(ctx, tx, source, sessionID, messageID, text, o)
		return err
	})
	if err = busyOrErr(err); err != nil {
		return Sent{}, err
	}
	return out, nil
}

// SendInTx is SendToWith inside the caller's transaction, for a caller that must commit its own
// writes and the message together (a task follow-up reopens its task in the same transaction). It
// takes the session's send lock first; the caller must not hold a lock that a send-lock holder
// waits for (the task or its attempt) before calling it. The returned error is not yet mapped to
// ErrBusy: a duplicate open turn aborts the transaction, and the caller's commit reports it.
func (s *Service) SendInTx(ctx context.Context, tx pgx.Tx, source Source, sessionID, messageID, text string, o SendOptions) (Sent, error) {
	text, err := checkTextOrAttachments(messageID, text, len(o.ImageIDs), len(o.FileIDs))
	if err != nil {
		return Sent{}, err
	}
	// The lock cancel also takes, before the status is read: no message is recorded after a
	// cancel commits. Stop and archive take no lock; the open-turn index and the status check
	// already keep them consistent with a send.
	if err := LockSend(ctx, tx, sessionID); err != nil {
		return Sent{}, err
	}
	q := dbq.New(tx)
	b, err := q.GetOwnedSessionBinding(ctx, dbq.GetOwnedSessionBindingParams{ID: sessionID, UserID: s.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		// Either not the owner's, or a session without a native binding.
		if sess, serr := q.GetSession(ctx, sessionID); serr == nil && sess.UserID == s.OwnerID {
			return Sent{}, conflict("Session has no native agent binding")
		}
		return Sent{}, ErrNotFound
	}
	if err != nil {
		return Sent{}, fmt.Errorf("get binding: %w", err)
	}
	if endedStatus(b.SessionStatus) {
		return Sent{}, conflict("This session is %s; start a new one.", b.SessionStatus)
	}
	if b.ArchivedAt != nil {
		return Sent{}, conflict("This session is archived; start a new one.")
	}
	if b.WorkspaceAgentName != nil && b.KagentSessionID == nil {
		return Sent{}, conflict("The workspace is not ready yet; try again when it is.")
	}
	steer := o.Steer && !slashCommand(text) && len(o.FileIDs) == 0 && len(o.ImageIDs) == 0
	if steer {
		ref, aerr := s.bindingAgentOf(b)
		steer = aerr == nil && s.IsSteerAgent(ref.Name)
	}
	r, err := s.record(ctx, tx, source, sessionID, messageID, text, steer)
	if err != nil {
		return Sent{}, err
	}
	if err := attachImages(ctx, tx, sessionID, messageID, o.ImageIDs); err != nil {
		return Sent{}, err
	}
	if err := attachFiles(ctx, tx, sessionID, messageID, o.FileIDs); err != nil {
		return Sent{}, err
	}
	return Sent{ConversationID: sessionID, MessageID: messageID, Queued: r.queued, Steered: r.steered}, nil
}

// LockSend takes the session's send lock in tx: the lock every send, cancel and task follow-up
// takes before it reads the session's state. It is reentrant within one transaction.
func LockSend(ctx context.Context, tx pgx.Tx, sessionID string) error {
	return db.XactLock(ctx, tx, "mainloop:send:"+sessionID)
}

// NewService builds the service from settings. k may be nil in a test that talks to no kagent. reg
// resolves providers; creds publishes the MCP credential of a binding before its Session is created;
// health stores a finished turn's observations in the transaction that ends it; waker readies a
// workspace session's runtime before each send. A test with none of these passes nil.
func NewService(cfg *config.Config, pool *pgxpool.Pool, k Kagent, reg *providers.Registry, creds *agentauth.Credentials,
	health HealthSink, waker Waker, prog *progress.Tracker, log *slog.Logger, opts ...ServiceOption) *Service {
	s := &Service{
		Pool: pool, Kagent: k, OwnerID: cfg.Identity.OwnerID, Log: log,
		Providers: reg, Credentials: creds, Health: health, Waker: waker, Progress: prog, ActorAtespace: cfg.Kagent.ActorAtespace,
		Agent:          kagent.AgentRef{Namespace: cfg.Kagent.Namespace, Name: cfg.Kagent.MainAgent},
		MainProvider:   cfg.Main.Provider,
		MainCodexAgent: kagent.AgentRef{Namespace: cfg.Kagent.Namespace, Name: cfg.Kagent.MainCodexAgent},
		Opts:           OptionsFrom(cfg.Sessions),
		MCPOrigin:      cfg.MCPOrigin(),
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// ServiceOption sets an optional collaborator of a [Service] at construction.
type ServiceOption func(*Service)

// WithDotfiles pins each native Session's agent dotfiles before it is created.
func WithDotfiles(p DotfilesPinner) ServiceOption { return func(s *Service) { s.Dotfiles = p } }
