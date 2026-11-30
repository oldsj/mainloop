package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/dotfiles"
)

// deliveriesShown is how many recent deliveries GET /main-thread lists.
const deliveriesShown = 20

// sessionStateTimeout bounds the best-effort read of the kagent session state.
const sessionStateTimeout = 3 * time.Second

// SessionsAPI serves chat and the main thread.
type SessionsAPI struct {
	Svc *Service
}

// NewAPI builds the API over the process's one session service.
func NewAPI(svc *Service) *SessionsAPI { return &SessionsAPI{Svc: svc} }

// SendMessage implements api.StrictServerInterface. The request has no message id, so each call
// is a new message; callers that need idempotency use Service.Send with their own id.
func (a *SessionsAPI) SendMessage(ctx context.Context, r api.SendMessageRequestObject) (api.SendMessageResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	conv := ""
	if r.Body.ConversationId != nil {
		conv = *r.Body.ConversationId
	}
	id := uuid.NewString()
	var imageIDs []string
	if r.Body.ImageIds != nil {
		imageIDs = *r.Body.ImageIds
	}
	var fileIDs []string
	if r.Body.FileIds != nil {
		fileIDs = *r.Body.FileIds
	}
	sent, err := a.Svc.SendWithAttachments(ctx, id, conv, r.Body.Message, Attachments{ImageIDs: imageIDs, FileIDs: fileIDs})
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Conversation not found")
	case errors.Is(err, ErrBusy):
		return nil, apierr.Conflict("A turn is already in progress for this conversation")
	case errors.Is(err, ErrConflict):
		return nil, conflictResponse(err)
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	case err != nil:
		return nil, err
	}
	resp := api.ChatResponse{
		ConversationId: sent.ConversationID, DeliveryMessageId: &sent.MessageID, Pending: true,
		Status: api.ChatResponseStatusOk,
	}
	if sent.Queued {
		resp.Status = api.ChatResponseStatusQueued
		return api.SendMessage202JSONResponse(resp), nil
	}
	return api.SendMessage200JSONResponse(resp), nil
}

// UploadChatImage implements api.StrictServerInterface. The upload is scoped to the main session
// and unattached until a POST /chat with its id claims it.
func (a *SessionsAPI) UploadChatImage(ctx context.Context, r api.UploadChatImageRequestObject) (api.UploadChatImageResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	ref, err := a.Svc.UploadImage(ctx, string(r.Body.MediaType), r.Body.Data)
	switch {
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.UploadChatImage200JSONResponse(api.ChatImageUploadResponse{
		Id: ref.ID, MediaType: ref.MediaType, SizeBytes: ref.SizeBytes,
	}), nil
}

// UploadSessionImage implements api.StrictServerInterface. The upload is scoped to the session and
// unattached until a message sent with its id claims it.
func (a *SessionsAPI) UploadSessionImage(ctx context.Context, r api.UploadSessionImageRequestObject) (api.UploadSessionImageResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	ref, err := a.Svc.UploadSessionImage(ctx, r.SessionId, string(r.Body.MediaType), r.Body.Data)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.UploadSessionImage200JSONResponse(api.ChatImageUploadResponse{
		Id: ref.ID, MediaType: ref.MediaType, SizeBytes: ref.SizeBytes,
	}), nil
}

// UploadSessionFile implements api.StrictServerInterface. The upload is scoped to the session and
// unattached until a message sent with its id claims it.
func (a *SessionsAPI) UploadSessionFile(ctx context.Context, r api.UploadSessionFileRequestObject) (api.UploadSessionFileResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	ref, err := a.Svc.UploadFile(ctx, r.SessionId, r.Body.Name, string(r.Body.MediaType), r.Body.Data)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.UploadSessionFile200JSONResponse(api.SessionFileRef{
		Id: ref.ID, Name: ref.Name, MediaType: api.SessionFileMediaType(ref.MediaType), SizeBytes: ref.SizeBytes,
	}), nil
}

// GetSessionFile implements api.StrictServerInterface. Only a file a message carries is served: an
// upload that nothing has claimed is not shown anywhere.
func (a *SessionsAPI) GetSessionFile(ctx context.Context, r api.GetSessionFileRequestObject) (api.GetSessionFileResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	if _, err := q.GetSessionRow(ctx, dbq.GetSessionRowParams{ID: r.SessionId, UserID: a.Svc.OwnerID}); errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("Session not found")
	} else if err != nil {
		return nil, err
	}
	f, err := q.GetMessageFile(ctx, dbq.GetMessageFileParams{ID: r.FileId, SessionID: r.SessionId})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("File not found")
	}
	if err != nil {
		return nil, err
	}
	return api.GetSessionFile200JSONResponse(api.SessionFileContent{
		Id: f.ID, Name: f.Name, MediaType: api.SessionFileMediaType(f.MediaType),
		SizeBytes: int(f.SizeBytes), Data: f.Data,
	}), nil
}

// GetConversation implements api.StrictServerInterface. The only conversation is the main
// session's; its messages are the mirrored user and assistant messages.
func (a *SessionsAPI) GetConversation(ctx context.Context, r api.GetConversationRequestObject) (api.GetConversationResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	c, err := q.GetConversationSummary(ctx, dbq.GetConversationSummaryParams{ID: r.ConversationId, UserID: a.Svc.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("Conversation not found")
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.ListSessionMessages(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	providers, err := a.messageProviders(ctx, q, c.ID)
	if err != nil {
		return nil, err
	}
	images, err := a.messageImages(ctx, q, c.ID)
	if err != nil {
		return nil, err
	}
	files, err := a.messageFiles(ctx, q, c.ID)
	if err != nil {
		return nil, err
	}
	msgs := make([]api.Message, 0, len(rows))
	for _, m := range rows {
		msgs = append(msgs, toMessage(m, providers[m.ID], images[m.ID], files[m.ID]))
	}
	title := c.Title
	return api.GetConversation200JSONResponse(api.ConversationResponse{
		Conversation: api.Conversation{
			Id: c.ID, UserId: c.UserID, Title: &title, MessageCount: int(c.MessageCount),
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		},
		Messages: msgs,
	}), nil
}

// GetMainThread implements api.StrictServerInterface. It only reads: before the reconciler has
// created the main session, session and native are null.
func (a *SessionsAPI) GetMainThread(ctx context.Context, _ api.GetMainThreadRequestObject) (api.GetMainThreadResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	topics, err := a.topics(ctx, q)
	if err != nil {
		return nil, err
	}
	info := api.MainThreadInfo{Mode: "native", Topics: topics}
	row, err := q.GetMainBinding(ctx, a.Svc.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.GetMainThread200JSONResponse(info), nil
	}
	if err != nil {
		return nil, err
	}
	native, err := a.native(ctx, q, nativeBinding{
		SessionID: row.SessionID, Kind: row.Kind, Role: row.Role, ParentSessionID: row.ParentSessionID,
		TopicID: row.TopicID, KagentSessionID: row.KagentSessionID, Model: row.Model, Turns: row.Turns,
		ModelOverride: row.ModelOverride, EffortOverride: row.EffortOverride,
	}, a.Svc.mainAgentName(row))
	if err != nil {
		return nil, err
	}
	st, err := a.Svc.stateOf(ctx, q, row)
	if err != nil {
		return nil, err
	}
	provider := providerInfo(st)
	info.ConversationId, info.SessionId, info.Native, info.Provider = &row.SessionID, &row.SessionID, native, &provider
	return api.GetMainThread200JSONResponse(info), nil
}

// providerInfo is the wire form of the main thread's provider state.
func providerInfo(st MainProviderState) api.MainProviderInfo {
	history := make([]api.MainProviderHistoryEntry, 0, len(st.History))
	for _, h := range st.History {
		history = append(history, api.MainProviderHistoryEntry{Provider: h.Provider, KagentSessionId: h.KagentSessionID})
	}
	var effective *api.MainProvider
	if st.Effective != nil {
		e := api.MainProvider(*st.Effective)
		effective = &e
	}
	var detail *string
	if st.Error != nil {
		if d := safeDetail(*st.Error); d != "" {
			detail = &d
		}
	}
	return api.MainProviderInfo{
		SessionId: st.SessionID, DesiredProvider: api.MainProvider(st.Desired), EffectiveProvider: effective,
		Status: api.MainProviderInfoStatus(st.Status), KagentSessionId: st.KagentSessionID, Error: detail,
		Recoverable: st.Recoverable, History: history,
	}
}

// GetMainProvider implements api.StrictServerInterface. It creates the main thread's rows when they
// are missing and contacts no provider.
func (a *SessionsAPI) GetMainProvider(ctx context.Context, _ api.GetMainProviderRequestObject) (api.GetMainProviderResponseObject, error) {
	st, err := a.Svc.MainProviderState(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetMainProvider200JSONResponse(providerInfo(st)), nil
}

// PutMainProvider implements api.StrictServerInterface.
func (a *SessionsAPI) PutMainProvider(ctx context.Context, r api.PutMainProviderRequestObject) (api.PutMainProviderResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	restart := r.Body.RestartFailed != nil && *r.Body.RestartFailed
	st, err := a.Svc.SelectMainProvider(ctx, string(r.Body.Provider), restart)
	switch {
	case errors.Is(err, ErrUnavailable):
		return nil, apierr.Unavailable("The agent runtime is not configured")
	case errors.Is(err, ErrConflict):
		return nil, conflictResponse(err)
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.PutMainProvider200JSONResponse(providerInfo(st)), nil
}

func (a *SessionsAPI) topics(ctx context.Context, q *dbq.Queries) ([]api.TopicLine, error) {
	rows, err := q.ListTopicLines(ctx, a.Svc.OwnerID)
	if err != nil {
		return nil, err
	}
	out := make([]api.TopicLine, 0, len(rows))
	for _, t := range rows {
		out = append(out, api.TopicLine{Name: t.Name, StatusLine: t.StatusLine, Pending: int(t.Pending)})
	}
	return out, nil
}

// nativeBinding is the part of a binding the identity strip shows.
type nativeBinding struct {
	SessionID       string
	Kind            string
	Role            dbstate.BindingRole
	ParentSessionID *string
	TopicID         *string
	KagentSessionID *string
	Model           *string
	ModelOverride   *string
	EffortOverride  *string
	Turns           int32
}

func (a *SessionsAPI) native(ctx context.Context, q *dbq.Queries, row nativeBinding, agentName string) (*api.NativeSessionInfo, error) {
	ds, err := q.ListSessionDeliveries(ctx, dbq.ListSessionDeliveriesParams{SessionID: row.SessionID, Limit: deliveriesShown})
	if err != nil {
		return nil, err
	}
	// The query returns the newest first, to cap at the newest; the view is oldest first, the order
	// the conversation reads in.
	slices.Reverse(ds)
	deliveries := make([]api.NativeDeliveryInfo, 0, len(ds))
	for _, d := range ds {
		var detail *string
		if d.Detail != nil {
			if s := safeDetail(*d.Detail); s != "" {
				detail = &s
			}
		}
		deliveries = append(deliveries, api.NativeDeliveryInfo{
			MessageId: d.ID, Source: d.Source, State: string(d.State),
			TaskId: d.TaskID, EvidenceRef: d.EvidenceRef, Detail: detail,
		})
	}
	// A turn is in flight only while it blocks a send, by the rule Send applies: an open delivery,
	// or an uncertain one still inside the hold.
	inFlight, unknown := false, false
	blocking, err := q.GetBlockingDelivery(ctx, dbq.GetBlockingDeliveryParams{
		SessionID: row.SessionID, HoldSeconds: a.Svc.opts().UncertainHold.Seconds(),
	})
	switch {
	case err == nil:
		inFlight, unknown = true, blocking.State == dbstate.DeliveryUncertain
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	n := &api.NativeSessionInfo{
		AgentName: agentName, Deliveries: deliveries, KagentSessionId: row.KagentSessionID,
		Kind: row.Kind, Model: row.Model, ParentSessionId: row.ParentSessionID,
		Role: string(row.Role), SessionId: row.SessionID, TurnInFlight: inFlight, Turns: int(row.Turns),
		ModelOverride: row.ModelOverride, EffortOverride: (*api.EffortLevel)(row.EffortOverride),
		Live: row.KagentSessionID != nil && *row.KagentSessionID != "" && a.Svc.IsLiveAgent(agentName),
	}
	n.AlwaysWarm = row.Role == dbstate.RoleMain && n.Live && a.Svc.MainAlwaysWarm()
	wf, err := q.GetBindingWebFetch(ctx, row.SessionID)
	if err != nil {
		return nil, err
	}
	n.WebFetch = api.SessionWebFetch{SessionId: wf.SessionID, Enabled: wf.WebFetch, FromTask: wf.FromTask}
	if row.TopicID != nil {
		if name, err := q.GetTopicName(ctx, *row.TopicID); err == nil {
			n.Topic = &name
		}
	}
	if st, err := q.GetStalledTurn(ctx, row.SessionID); err == nil {
		n.StalledTurn = turnStall(row.SessionID, row.Role == dbstate.RoleMain, st)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if pin, ok, err := dotfiles.Latest(ctx, q, row.SessionID); err != nil {
		return nil, err
	} else if ok {
		n.Dotfiles = dotfilesView(pin)
	}
	restartable, err := a.Svc.isRestartable(ctx, row.SessionID)
	if err != nil {
		return nil, err
	}
	n.Restartable = &restartable
	state, observation, note := a.sessionState(ctx, row)
	n.SessionState, n.PreparationObservation = state, observation
	if unknown {
		note = "delivery unknown: the last message was not replayed; new messages wait until this is settled, then check the reply and send again if needed"
	} else if lastAttempted(deliveries) == string(dbstate.DeliveryUncertain) {
		// Past the hold and not yet settled by the delivery loop: sends are open again. A message
		// queued behind it has not been attempted yet and says nothing about this, so it is skipped
		// when looking for the last one that was.
		note = "delivery unknown: the last message was not sent again; check the reply, then send again if needed"
	}
	if note != "" {
		n.Note = &note
	}
	return n, nil
}

// dotfilesView is the API shape of a session's dotfiles pin.
func dotfilesView(p dotfiles.Pinned) *api.SessionDotfiles {
	v := &api.SessionDotfiles{
		Status: api.SessionDotfilesStatus(p.Status), Reason: p.Reason,
		Repository: p.Repository, Ref: p.Ref, Path: p.Path,
	}
	if p.Commit != "" {
		v.Commit = &p.Commit
	}
	if p.Digest != "" {
		v.Digest = &p.Digest
	}
	return v
}

// lastAttempted is the state of the newest delivery that is not itself still queued, or "" when
// every delivery shown is queued (nothing has been attempted yet).
func lastAttempted(ds []api.NativeDeliveryInfo) string {
	for i := len(ds) - 1; i >= 0; i-- {
		if ds[i].State != string(dbstate.DeliveryQueued) {
			return ds[i].State
		}
	}
	return ""
}

// sessionState reads the kagent session once, best effort: kagent being down must not take the
// main thread view down with it. The state and the preparation observation both come from that one
// GetSession reply; a reply whose runtime fields cannot be projected counts as unavailable.
func (a *SessionsAPI) sessionState(ctx context.Context, row nativeBinding) (state *string, observation *api.NativePreparationObservation, note string) {
	if a.Svc.Kagent == nil || row.KagentSessionID == nil || *row.KagentSessionID == "" {
		return nil, nil, ""
	}
	ctx, cancel := context.WithTimeout(ctx, sessionStateTimeout)
	defer cancel()
	sess, err := a.Svc.Kagent.ObserveSession(ctx, *row.KagentSessionID)
	if err != nil {
		return nil, nil, "kagent session unavailable: " + safeDetail(err.Error())
	}
	observation, err = projectPreparation(sess)
	if err != nil {
		return nil, nil, "kagent session unavailable: " + err.Error()
	}
	s := strings.ToLower(strings.TrimPrefix(sess.GetState().String(), "RUNTIME_STATE_"))
	return &s, observation, ""
}

// toSession is the wire shape of a session row. needsOwner is the session's needs_owner: whether it
// has an attention item the owner can see (the attention_visible view).
func toSession(r dbq.GetSessionRowRow, needsOwner bool) api.Session {
	return api.Session{
		AgentKind: r.AgentKind, ArchivedAt: r.ArchivedAt, BaseBranch: r.BaseBranch, BranchName: r.BranchName,
		Color: r.Color, CommitSha: r.CommitSha, CompletedAt: r.CompletedAt, CreatedAt: r.CreatedAt,
		Description: r.Description, Error: r.Error, Id: r.ID, Model: r.Model, NeedsOwner: needsOwner,
		ParentSessionId: r.ParentSessionID, ProjectId: r.ProjectID, Prompt: r.Prompt, RepoUrl: r.RepoURL,
		Result: resultOf(r.Result), StartedAt: r.StartedAt, Status: api.SessionStatus(r.Status),
		Summary: r.Summary, Title: r.Title, Topic: r.Topic, UserId: r.UserID,
	}
}

func resultOf(raw json.RawMessage) *map[string]interface{} {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]interface{}
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	return &m
}

func listRow(r dbq.ListSessionRowsRow, needsOwner bool) api.Session {
	return toSession(dbq.GetSessionRowRow(r), needsOwner)
}

// needsOwner reads one session's needs_owner from the attention visibility rule.
func (a *SessionsAPI) needsOwner(ctx context.Context, q *dbq.Queries, id string) (bool, error) {
	return q.SessionNeedsOwner(ctx, dbq.SessionNeedsOwnerParams{OwnerID: a.Svc.OwnerID, SessionID: &id})
}

// ListSessions implements api.StrictServerInterface: the owner's sessions other than the main
// thread, newest first.
func (a *SessionsAPI) ListSessions(ctx context.Context, r api.ListSessionsRequestObject) (api.ListSessionsResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	rows, err := q.ListSessionRows(ctx, dbq.ListSessionRowsParams{UserID: a.Svc.OwnerID, Status: r.Params.Status, Hidden: r.Params.Hidden})
	if err != nil {
		return nil, err
	}
	// One read of the same view for the whole list, however many sessions it holds.
	needing, err := q.ListSessionsNeedingOwner(ctx, a.Svc.OwnerID)
	if err != nil {
		return nil, err
	}
	needs := make(map[string]bool, len(needing))
	for _, n := range needing {
		needs[n.SessionID] = true
	}
	out := make(api.ListSessions200JSONResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, listRow(row, needs[row.ID]))
	}
	return out, nil
}

// CreateSession implements api.StrictServerInterface.
func (a *SessionsAPI) CreateSession(ctx context.Context, r api.CreateSessionRequestObject) (api.CreateSessionResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	n := NewSession{Title: r.Body.Title, Description: r.Body.Description, Prompt: r.Body.Prompt, RepoURL: r.Body.RepoUrl, Model: r.Body.Model, Hidden: r.Body.Hidden != nil && *r.Body.Hidden}
	if r.Body.AgentKind != nil {
		n.AgentKind = *r.Body.AgentKind
	}
	id, err := a.Svc.Create(ctx, n)
	switch {
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	row, err := dbq.New(a.Svc.Pool).GetSessionRow(ctx, dbq.GetSessionRowParams{ID: id, UserID: a.Svc.OwnerID})
	if err != nil {
		return nil, err
	}
	// A session that was just made has no attention item yet.
	return api.CreateSession200JSONResponse(toSession(row, false)), nil
}

// GetSession implements api.StrictServerInterface.
func (a *SessionsAPI) GetSession(ctx context.Context, r api.GetSessionRequestObject) (api.GetSessionResponseObject, error) {
	row, err := dbq.New(a.Svc.Pool).GetSessionRow(ctx, dbq.GetSessionRowParams{ID: r.SessionId, UserID: a.Svc.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("Session not found")
	}
	if err != nil {
		return nil, err
	}
	needs, err := a.needsOwner(ctx, dbq.New(a.Svc.Pool), row.ID)
	if err != nil {
		return nil, err
	}
	return api.GetSession200JSONResponse(toSession(row, needs)), nil
}

// GetSessionConversation implements api.StrictServerInterface.
func (a *SessionsAPI) GetSessionConversation(ctx context.Context, r api.GetSessionConversationRequestObject) (api.GetSessionConversationResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	row, err := q.GetSessionRow(ctx, dbq.GetSessionRowParams{ID: r.SessionId, UserID: a.Svc.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("Session not found")
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.ListSessionMessages(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	providers, err := a.messageProviders(ctx, q, row.ID)
	if err != nil {
		return nil, err
	}
	needs, err := a.needsOwner(ctx, q, row.ID)
	if err != nil {
		return nil, err
	}
	files, err := a.messageFiles(ctx, q, row.ID)
	if err != nil {
		return nil, err
	}
	images, err := a.messageImages(ctx, q, row.ID)
	if err != nil {
		return nil, err
	}
	msgs := make([]api.Message, 0, len(rows))
	for _, m := range rows {
		msgs = append(msgs, toMessage(m, providers[m.ID], images[m.ID], files[m.ID]))
	}
	return api.GetSessionConversation200JSONResponse(api.SessionConversationResponse{Messages: msgs, Session: toSession(row, needs)}), nil
}

// GetSessionNative implements api.StrictServerInterface. A session without a native binding is 404.
func (a *SessionsAPI) GetSessionNative(ctx context.Context, r api.GetSessionNativeRequestObject) (api.GetSessionNativeResponseObject, error) {
	q := dbq.New(a.Svc.Pool)
	b, err := q.GetOwnedSessionBinding(ctx, dbq.GetOwnedSessionBindingParams{ID: r.SessionId, UserID: a.Svc.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apierr.NotFound("Session has no native agent binding")
	}
	if err != nil {
		return nil, err
	}
	name := ""
	if b.Role == dbstate.RoleMain {
		name = a.Svc.Agent.Name
	}
	if ref, err := a.Svc.bindingAgentOf(b); err == nil {
		name = ref.Name
	}
	info, err := a.native(ctx, q, nativeBinding{
		SessionID: b.SessionID, Kind: b.Kind, Role: b.Role, ParentSessionID: b.ParentSessionID,
		TopicID: b.TopicID, KagentSessionID: b.KagentSessionID, Model: b.Model, Turns: b.Turns,
		ModelOverride: b.ModelOverride, EffortOverride: b.EffortOverride,
	}, name)
	if err != nil {
		return nil, err
	}
	return api.GetSessionNative200JSONResponse(*info), nil
}

// SetSessionModel implements api.StrictServerInterface.
func (a *SessionsAPI) SetSessionModel(ctx context.Context, r api.SetSessionModelRequestObject) (api.SetSessionModelResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	st, err := a.Svc.SetModelOverride(ctx, r.SessionId, r.Body.Model)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case err != nil:
		return nil, err
	}
	return api.SetSessionModel200JSONResponse(toModelEffort(st)), nil
}

// SetSessionEffort implements api.StrictServerInterface.
func (a *SessionsAPI) SetSessionEffort(ctx context.Context, r api.SetSessionEffortRequestObject) (api.SetSessionEffortResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	var effort *string
	if r.Body.Effort != nil {
		s := string(*r.Body.Effort)
		effort = &s
	}
	st, err := a.Svc.SetEffortOverride(ctx, r.SessionId, effort)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.SetSessionEffort200JSONResponse(toModelEffort(st)), nil
}

// SetSessionWebFetch implements api.StrictServerInterface.
func (a *SessionsAPI) SetSessionWebFetch(ctx context.Context, r api.SetSessionWebFetchRequestObject) (api.SetSessionWebFetchResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	st, err := a.Svc.SetWebFetch(ctx, r.SessionId, r.Body.Enabled)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case err != nil:
		return nil, err
	}
	return api.SetSessionWebFetch200JSONResponse(st), nil
}

// ListSessionDefaults implements api.StrictServerInterface.
func (a *SessionsAPI) ListSessionDefaults(ctx context.Context, _ api.ListSessionDefaultsRequestObject) (api.ListSessionDefaultsResponseObject, error) {
	ds, err := a.Svc.SessionDefaults(ctx)
	if err != nil {
		return nil, err
	}
	return api.ListSessionDefaults200JSONResponse(toSessionDefaults(ds)), nil
}

// SetSessionDefault implements api.StrictServerInterface.
func (a *SessionsAPI) SetSessionDefault(ctx context.Context, r api.SetSessionDefaultRequestObject) (api.SetSessionDefaultResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	ds, err := a.Svc.SetSessionDefault(ctx, SessionDefault{
		Role: string(r.Body.Role), Provider: r.Body.Provider, Model: r.Body.Model, Effort: (*string)(r.Body.Effort),
	})
	switch {
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	return api.SetSessionDefault200JSONResponse(toSessionDefaults(ds)), nil
}

func toSessionDefaults(ds []SessionDefault) api.SessionDefaults {
	out := api.SessionDefaults{Defaults: make([]api.SessionDefault, 0, len(ds))}
	for _, d := range ds {
		out.Defaults = append(out.Defaults, api.SessionDefault{
			Role: api.SessionDefaultRole(d.Role), Provider: d.Provider, Model: d.Model, Effort: (*api.EffortLevel)(d.Effort),
		})
	}
	return out
}

// toModelEffort is the wire form of a session's /model and /effort override state.
func toModelEffort(st ModelEffortState) api.SessionModelEffort {
	return api.SessionModelEffort{SessionId: st.SessionID, Model: st.Model, Effort: (*api.EffortLevel)(st.Effort)}
}

// SendSessionMessage implements api.StrictServerInterface. Like POST /chat, each call is a new
// message; at most one turn is open per session.
func (a *SessionsAPI) SendSessionMessage(ctx context.Context, r api.SendSessionMessageRequestObject) (api.SendSessionMessageResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	id := uuid.NewString()
	if r.Body.MessageId != nil {
		id = r.Body.MessageId.String()
	}
	var fileIDs, imageIDs []string
	if r.Body.FileIds != nil {
		fileIDs = *r.Body.FileIds
	}
	if r.Body.ImageIds != nil {
		imageIDs = *r.Body.ImageIds
	}
	sent, err := a.Svc.SendToWith(ctx, SourceUser, r.SessionId, id, r.Body.Message,
		SendOptions{Steer: r.Body.Steer != nil && *r.Body.Steer, FileIDs: fileIDs, ImageIDs: imageIDs})
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrBusy):
		return nil, apierr.Conflict("A turn is already in progress for this session")
	case errors.Is(err, ErrConflict):
		return nil, conflictResponse(err)
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case err != nil:
		return nil, err
	}
	switch {
	case sent.Steered:
		return api.SendSessionMessage202JSONResponse(api.SessionMessageResponse{
			MessageId: id, Status: api.SessionMessageResponseStatusSteered,
		}), nil
	case sent.Queued:
		return api.SendSessionMessage202JSONResponse(api.SessionMessageResponse{
			MessageId: id, Status: api.SessionMessageResponseStatusQueued,
		}), nil
	}
	return api.SendSessionMessage200JSONResponse(api.SessionMessageResponse{MessageId: id, Status: api.SessionMessageResponseStatusOk}), nil
}

// StopTurn implements api.StrictServerInterface.
func (a *SessionsAPI) StopTurn(ctx context.Context, r api.StopTurnRequestObject) (api.StopTurnResponseObject, error) {
	out, err := a.Svc.Stop(ctx, r.SessionId)
	var unconfirmed *UnconfirmedError
	var kerr *KagentError
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrConflict):
		return nil, apierr.Conflict(reason(err, ErrConflict))
	case errors.As(err, &unconfirmed):
		return nil, apierr.Conflict(unconfirmed.Detail)
	case errors.As(err, &kerr):
		a.Svc.log().WarnContext(ctx, "stop turn failed in kagent", "session_id", r.SessionId, "error", kerr.Err)
		return nil, apierr.BadGateway("Could not stop the turn: " + safeDetail(kerr.Err.Error()))
	case err != nil:
		return nil, err
	}
	return api.StopTurn200JSONResponse(api.SessionStopTurnResponse{Status: api.SessionStopTurnResponseStatus(out)}), nil
}

// RestartSession implements api.StrictServerInterface.
func (a *SessionsAPI) RestartSession(ctx context.Context, r api.RestartSessionRequestObject) (api.RestartSessionResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	res, err := a.Svc.Restart(ctx, r.SessionId, r.Body.RequestId.String())
	var kerr *KagentError
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrConflict):
		return nil, apierr.Conflict(reason(err, ErrConflict))
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case errors.As(err, &kerr):
		return nil, apierr.BadGateway("Could not restart the session: " + safeDetail(kerr.Err.Error()))
	case err != nil:
		return nil, err
	}
	failed := res.Failed
	if len(failed) > 100 {
		failed = failed[:100]
	}
	return api.RestartSession200JSONResponse(api.SessionRestartResponse{
		Status: api.SessionRestartResponseStatus(res.Outcome), FailedMessageIds: failed,
	}), nil
}

// GetSessionDotfiles implements api.StrictServerInterface.
func (a *SessionsAPI) GetSessionDotfiles(ctx context.Context, r api.GetSessionDotfilesRequestObject) (api.GetSessionDotfilesResponseObject, error) {
	info, err := a.Svc.SessionDotfiles(ctx, r.SessionId)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case err != nil:
		return nil, err
	}
	out := api.SessionDotfilesInfo{Behind: info.Behind, Refreshable: info.Refreshable}
	if info.Current != nil {
		out.Current = dotfilesView(*info.Current)
	}
	if h := info.Source; h != nil {
		out.Source = &api.DotfilesHead{Repository: h.Repository, Ref: h.Ref, Path: h.Path, Reason: h.Reason}
		if h.Commit != "" {
			out.Source.Commit = &h.Commit
		}
	}
	if info.Refresh != nil {
		v := refreshView(*info.Refresh)
		out.Refresh = &v
	}
	return api.GetSessionDotfiles200JSONResponse(out), nil
}

// RefreshSessionDotfiles implements api.StrictServerInterface.
func (a *SessionsAPI) RefreshSessionDotfiles(ctx context.Context, r api.RefreshSessionDotfilesRequestObject) (api.RefreshSessionDotfilesResponseObject, error) {
	if r.Body == nil {
		return nil, apierr.Invalid("the body is required")
	}
	res, err := a.Svc.RefreshDotfiles(ctx, r.SessionId, r.Body.RequestId.String())
	var kerr *KagentError
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrConflict):
		return nil, conflictResponse(err)
	case errors.Is(err, ErrInvalid):
		return nil, apierr.Invalid(reason(err, ErrInvalid))
	case errors.As(err, &kerr):
		return nil, apierr.BadGateway("Could not refresh the session's dotfiles: " + safeDetail(kerr.Err.Error()))
	case err != nil:
		return nil, err
	}
	return api.RefreshSessionDotfiles200JSONResponse(refreshView(res)), nil
}

// refreshView is the API shape of a dotfiles refresh.
func refreshView(r DotfilesRefresh) api.SessionDotfilesRefresh {
	v := api.SessionDotfilesRefresh{
		Id: r.ID, State: api.SessionDotfilesRefreshState(r.State), Reason: api.SessionDotfilesRefreshReason(r.Reason),
		CreatedAt: r.CreatedAt,
	}
	if r.Dotfiles != nil {
		v.Dotfiles = dotfilesView(*r.Dotfiles)
	}
	return v
}

// CancelSession implements api.StrictServerInterface.
func (a *SessionsAPI) CancelSession(ctx context.Context, r api.CancelSessionRequestObject) (api.CancelSessionResponseObject, error) {
	res, err := a.Svc.Cancel(ctx, r.SessionId)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrConflict):
		return nil, apierr.Conflict(reason(err, ErrConflict))
	case err != nil:
		return nil, err
	}
	return api.CancelSession200JSONResponse(api.SessionCancelResponse{
		Agent: api.SessionCancelResponseAgent(res.Agent), Status: api.SessionCancelResponseStatus(res.Status),
	}), nil
}

// ArchiveSession implements api.StrictServerInterface.
func (a *SessionsAPI) ArchiveSession(ctx context.Context, r api.ArchiveSessionRequestObject) (api.ArchiveSessionResponseObject, error) {
	err := a.Svc.Archive(ctx, r.SessionId)
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, apierr.NotFound("Session not found")
	case errors.Is(err, ErrConflict):
		return nil, apierr.Conflict(reason(err, ErrConflict))
	case err != nil:
		return nil, err
	}
	return api.ArchiveSession200JSONResponse(api.SessionArchiveResponse{Status: api.Archived}), nil
}

// conflictResponse is the 409 for an ErrConflict: with its stable code when it has one.
func conflictResponse(err error) *apierr.Error {
	var c *codedConflict
	if errors.As(err, &c) {
		return apierr.ConflictCode(c.msg, c.code)
	}
	return apierr.Conflict(reason(err, ErrConflict))
}

// toMessage maps a stored message. Only a user message has a source, from its delivery; only an
// assistant message has a provider, looked up by the caller from messageProviders. images is the
// message's pasted images, looked up by the caller from messageImages; nil for a worker session's
// message, which never has any. files is its attached or shared files, from messageFiles.
func toMessage(m dbq.ListSessionMessagesRow, provider string, images []api.ChatMessageImage, files []api.MessageFile) api.Message {
	msg := api.Message{
		Id: m.ID, ConversationId: m.SessionID, Role: api.MessageRole(m.Role),
		Content: m.Content, CreatedAt: m.CreatedAt,
	}
	if m.Source != "" {
		src := api.MessageSource(m.Source)
		msg.Source = &src
	}
	if provider != "" {
		p := api.MessageProvider(provider)
		msg.Provider = &p
	}
	if len(images) > 0 {
		msg.Images = &images
	}
	if len(files) > 0 {
		msg.Files = &files
	}
	return msg
}

// messageFiles maps a message id to the files attached to or shared in it, without their bytes, for
// a conversation's messages in one read.
func (a *SessionsAPI) messageFiles(ctx context.Context, q *dbq.Queries, sessionID string) (map[string][]api.MessageFile, error) {
	rows, err := q.ListMessageFilesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]api.MessageFile, len(rows))
	for _, r := range rows {
		if r.MessageID == nil {
			continue
		}
		out[*r.MessageID] = append(out[*r.MessageID], api.MessageFile{
			Id: r.ID, Name: r.Name, MediaType: api.SessionFileMediaType(r.MediaType),
			SizeBytes: int(r.SizeBytes), Direction: api.MessageFileDirection(r.Direction),
		})
	}
	return out, nil
}

// messageImages maps a message id to the images pasted into it, for a conversation's messages in
// one read. Only the main chat ever has any: a worker session's conversation does not call this.
func (a *SessionsAPI) messageImages(ctx context.Context, q *dbq.Queries, sessionID string) (map[string][]api.ChatMessageImage, error) {
	rows, err := q.ListMessageImagesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]api.ChatMessageImage, len(rows))
	for _, r := range rows {
		if r.MessageID == nil {
			continue
		}
		out[*r.MessageID] = append(out[*r.MessageID], api.ChatMessageImage{
			Id: r.ID, MediaType: r.MediaType, Data: r.Data,
		})
	}
	return out, nil
}

// messageProviders maps a mirrored reply's message id to the provider whose native Session wrote
// it. It walks the deliveries that carry a kagent_session_id (deliver.go sets it when it sends the
// message, naming the Session the turn ran on) and recomputes each reply's id the same way
// deliver.go derived it when mirroring: a cancelled turn's stop note from the delivery's own id,
// otherwise from its task id. The Session id is then attributed to a provider from the binding's
// current identity and, for a main thread that has switched, its retired identities in
// main_provider_history. A delivery whose Session cannot be attributed to claude or codex, or whose
// reply was never mirrored, is simply absent from the result.
func (a *SessionsAPI) messageProviders(ctx context.Context, q *dbq.Queries, sessionID string) (map[string]string, error) {
	deliveries, err := q.ListSessionDeliveriesForProvider(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if len(deliveries) == 0 {
		return nil, nil
	}
	providerOf := map[string]string{}
	b, err := q.GetAgentBinding(ctx, sessionID)
	switch {
	case err == nil:
		if b.KagentSessionID != nil && validProvider(b.Kind) {
			providerOf[*b.KagentSessionID] = b.Kind
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	history, err := q.ListMainProviderHistory(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for _, h := range history {
		if h.KagentSessionID != nil && validProvider(h.Provider) {
			providerOf[*h.KagentSessionID] = h.Provider
		}
	}
	out := make(map[string]string, len(deliveries))
	for _, d := range deliveries {
		provider, ok := providerOf[*d.KagentSessionID]
		if !ok {
			continue
		}
		var mid string
		switch d.State {
		case dbstate.DeliveryCancelled:
			mid = stopNoteID(d.ID)
		case dbstate.DeliveryCompleted, dbstate.DeliveryFailed:
			if d.TaskID == nil {
				continue
			}
			mid = assistantID(sessionID, a2a.TaskID(*d.TaskID))
		default:
			continue
		}
		out[mid] = provider
	}
	return out, nil
}
