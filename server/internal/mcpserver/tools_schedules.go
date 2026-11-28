package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/api"
	"github.com/oldsj/mainloop/server/internal/apierr"
	"github.com/oldsj/mainloop/server/internal/db"
)

// ScheduleAPI is the schedules domain the schedule_* tools call: the same handlers that serve the
// /schedules routes, so the tools and the routes share one ownership rule, one idempotency key and
// one set of refusals. *schedules.SchedulesAPI implements it.
type ScheduleAPI interface {
	ListSchedules(context.Context, api.ListSchedulesRequestObject) (api.ListSchedulesResponseObject, error)
	CreateSchedule(context.Context, api.CreateScheduleRequestObject) (api.CreateScheduleResponseObject, error)
	GetSchedule(context.Context, api.GetScheduleRequestObject) (api.GetScheduleResponseObject, error)
	UpdateSchedule(context.Context, api.UpdateScheduleRequestObject) (api.UpdateScheduleResponseObject, error)
	DeleteSchedule(context.Context, api.DeleteScheduleRequestObject) (api.DeleteScheduleResponseObject, error)
}

const (
	maxSchedulePrompt = 32768
	// schedulePreview is how much of a prompt schedule_list shows per schedule; the full prompt is
	// in the create or update result and in the web UI.
	schedulePreview = 300
	maxTimeoutSecs  = 9223372036
)

// scheduleTools are main's cron timers (docs/specs/scheduled-runs.md): a schedule that kagent
// owns and fires, each firing becoming a Mainloop session on the schedule's Agent.
func (s *Server) scheduleTools() []Tool {
	id := stringSchema(1, 100)
	timeout := map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": maxTimeoutSecs}
	fields := func() map[string]any {
		return map[string]any{
			"name":                      optional(stringSchema(0, 200)),
			"schedule":                  stringSchema(1, 256),
			"time_zone":                 optional(stringSchema(0, 253)),
			"prompt":                    stringSchema(1, maxSchedulePrompt),
			"paused":                    optional(map[string]any{"type": "boolean"}),
			"execution_timeout_seconds": optional(timeout),
		}
	}
	create := fields()
	create["request_id"] = stringSchema(1, 128)
	create["agent_namespace"] = optional(stringSchema(1, 63))
	create["agent_name"] = optional(stringSchema(1, 253))
	update := fields()
	update["schedule_id"] = id
	update["etag"] = optional(stringSchema(1, 100))
	// An update names only what changes.
	update["schedule"] = optional(stringSchema(1, 256))
	update["prompt"] = optional(stringSchema(1, maxSchedulePrompt))
	return []Tool{
		{
			Name: agentauth.ToolScheduleList,
			Description: "List this deployment's cron schedules: id, name, Agent, five-field cron line, time zone, paused, next run " +
				"and the start of the prompt. limit is at most 100 (default 20); follow next_page_token until it is null, since a page " +
				"can hold fewer items than the limit.",
			InputSchema: objectSchema(map[string]any{
				"limit":      optional(map[string]any{"type": "integer", "minimum": 1, "maximum": 100}),
				"page_token": optional(stringSchema(1, 128)),
			}),
			Handle: s.scheduleList,
		},
		{
			Name: agentauth.ToolScheduleCreate,
			Description: "Create a cron schedule: on each firing kagent starts a new session on the Agent and sends it the prompt. " +
				"schedule is five fields (minute hour day-of-month month day-of-week; no @daily macros); time_zone is an IANA name " +
				"(blank is UTC). agent_namespace and agent_name default to your own Agent, and must be one of this deployment's. " +
				"A failed firing opens one inbox item. Supply a stable request_id: a retry with it returns the same schedule and " +
				"never makes a second; the same request_id with other arguments is a conflict.",
			InputSchema: objectSchema(create, "request_id", "schedule", "prompt"),
			Handle:      s.scheduleCreate,
		},
		{
			Name: agentauth.ToolScheduleUpdate,
			Description: "Change a schedule. Name only the fields that change; the rest keep their values. paused=true pauses it and " +
				"paused=false resumes it. A change applies to firings reserved after the update. etag is the one from your last " +
				"read; without it the update builds on the schedule as it is now. A schedule changed since the etag is refused " +
				"as stale (read it again).",
			InputSchema: objectSchema(update, "schedule_id"),
			Handle:      s.scheduleUpdate,
		},
		{
			Name: agentauth.ToolScheduleDelete,
			Description: "Delete a schedule: no further firings. Sessions it already started stay. Deleting a schedule that is " +
				"already deleted succeeds.",
			InputSchema: objectSchema(map[string]any{"schedule_id": id}, "schedule_id"),
			Handle:      s.scheduleDelete,
		},
	}
}

func (s *Server) schedulesReady() error {
	if s.Schedules == nil || s.Pool == nil {
		return failure("unavailable", "scheduled runs are not available")
	}
	return nil
}

// scheduleWriteGuard re-checks the caller's credential under a lock before a write reaches kagent
// or the registry: neither runs inside a guarded transaction (the registry writes go straight to the
// pool and the calls to kagent are network I/O), so the check is its own transaction.
func (s *Server) scheduleWriteGuard(ctx context.Context) error {
	return db.InTx(ctx, s.Pool, func(pgx.Tx) error { return nil })
}

// scheduleFailure turns a schedules refusal into the tool's "[code] message" failure.
func scheduleFailure(err error) error {
	var he *apierr.Error
	if !errors.As(err, &he) {
		return err
	}
	switch he.Status {
	case 403:
		return failure("forbidden", he.Message)
	case 404:
		return failure("not_found", he.Message)
	case 409:
		return failure("conflict", he.Message)
	case 412:
		return failure("stale_etag", he.Message)
	case 422:
		return failure("validation", he.Message)
	case 502, 503:
		return failure("unavailable", he.Message)
	}
	return err
}

func scheduleMap(sc api.ScheduledRunOutput, preview bool) map[string]any {
	prompt := sc.Config.Prompt
	m := map[string]any{
		"id": sc.Id, "etag": sc.Etag,
		"agent_namespace": sc.Agent.Namespace, "agent_name": sc.Agent.Name,
		"name": sc.Config.Name, "schedule": sc.Config.Schedule, "time_zone": sc.Config.TimeZone,
		"paused": sc.Config.Paused, "execution_timeout_seconds": sc.Config.ExecutionTimeoutSeconds,
		"next_execution_time": nil,
		"created_at":          sc.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		"updated_at":          sc.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	if sc.NextExecutionTime != nil {
		m["next_execution_time"] = sc.NextExecutionTime.UTC().Format("2006-01-02T15:04:05Z")
	}
	if preview && utf8.RuneCountInString(prompt) > schedulePreview {
		m["prompt_preview"] = string([]rune(prompt)[:schedulePreview])
	} else if preview {
		m["prompt_preview"] = prompt
	} else {
		m["prompt"] = prompt
	}
	return m
}

func scheduleLine(sc api.ScheduledRunOutput) string {
	state := "active"
	if sc.Config.Paused {
		state = "paused"
	}
	line := fmt.Sprintf("%s %q on %s/%s, %s (%s, %s)", sc.Id, sc.Config.Name, sc.Agent.Namespace, sc.Agent.Name, sc.Config.Schedule, sc.Config.TimeZone, state)
	if sc.NextExecutionTime != nil {
		line += ", next " + sc.NextExecutionTime.UTC().Format("2006-01-02 15:04Z")
	}
	return line
}

func scheduleResult(verb string, sc api.ScheduledRunOutput) Result {
	line := verb + " schedule " + scheduleLine(sc)
	m := scheduleMap(sc, false)
	m["text"] = line
	return Result{Text: line, Structured: m}
}

func (s *Server) scheduleList(ctx context.Context, _ agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in struct {
		Limit     *int    `json:"limit"`
		PageToken *string `json:"page_token"`
	}
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	limit := 20
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > 100 {
		return Result{}, errValidation
	}
	if in.PageToken != nil && (*in.PageToken == "" || len(*in.PageToken) > 128) {
		return Result{}, errValidation
	}
	if err := s.schedulesReady(); err != nil {
		return Result{}, err
	}
	resp, err := s.Schedules.ListSchedules(ctx, api.ListSchedulesRequestObject{
		Params: api.ListSchedulesParams{Limit: &limit, PageToken: in.PageToken},
	})
	if err != nil {
		return Result{}, scheduleFailure(err)
	}
	page, ok := resp.(api.ListSchedules200JSONResponse)
	if !ok {
		return Result{}, failure("unavailable", "unexpected answer from the schedules service")
	}
	items := make([]map[string]any, 0, len(page.Items))
	lines := make([]string, 0, len(page.Items))
	for _, sc := range page.Items {
		items = append(items, scheduleMap(sc, true))
		lines = append(lines, scheduleLine(sc))
	}
	var next any
	if page.NextPageToken != nil {
		next = *page.NextPageToken
	}
	line := fmt.Sprintf("%d schedule(s)", len(items))
	if len(lines) > 0 {
		line += "\n" + strings.Join(lines, "\n")
	}
	return Result{Text: line, Structured: map[string]any{"schedules": items, "next_page_token": next, "text": line}}, nil
}

// scheduleConfigFields are the config fields a create or update carries.
type scheduleConfigFields struct {
	Name                    *string  `json:"name"`
	Schedule                *string  `json:"schedule"`
	TimeZone                *string  `json:"time_zone"`
	Prompt                  *string  `json:"prompt"`
	Paused                  *bool    `json:"paused"`
	ExecutionTimeoutSeconds *float64 `json:"execution_timeout_seconds"`
}

// check refuses what the contract bounds, before anything is sent.
func (f scheduleConfigFields) check() error {
	if f.Name != nil && utf8.RuneCountInString(*f.Name) > 200 {
		return errValidation
	}
	if f.Schedule != nil && (strings.TrimSpace(*f.Schedule) == "" || utf8.RuneCountInString(*f.Schedule) > 256) {
		return errValidation
	}
	if f.TimeZone != nil && utf8.RuneCountInString(*f.TimeZone) > 253 {
		return errValidation
	}
	if f.Prompt != nil && (strings.TrimSpace(*f.Prompt) == "" || len(*f.Prompt) > maxSchedulePrompt) {
		return errValidation
	}
	if f.ExecutionTimeoutSeconds != nil && (*f.ExecutionTimeoutSeconds <= 0 || *f.ExecutionTimeoutSeconds > maxTimeoutSecs) {
		return errValidation
	}
	return nil
}

func (s *Server) scheduleCreate(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in struct {
		scheduleConfigFields
		RequestID      string  `json:"request_id"`
		AgentNamespace *string `json:"agent_namespace"`
		AgentName      *string `json:"agent_name"`
	}
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	if n := len(in.RequestID); n < 1 || n > 128 || in.Schedule == nil || in.Prompt == nil {
		return Result{}, errValidation
	}
	if err := in.check(); err != nil {
		return Result{}, err
	}
	ns, name := a.AgentNamespace, a.AgentName
	switch {
	case in.AgentNamespace != nil && in.AgentName != nil:
		ns, name = *in.AgentNamespace, *in.AgentName
	case in.AgentNamespace != nil || in.AgentName != nil:
		return Result{}, failure("validation", "name both agent_namespace and agent_name, or neither")
	case ns == "" || name == "":
		return Result{}, failure("validation", "your own Agent is unknown; name agent_namespace and agent_name")
	}
	if err := s.schedulesReady(); err != nil {
		return Result{}, err
	}
	if err := s.scheduleWriteGuard(ctx); err != nil {
		return Result{}, err
	}
	resp, err := s.Schedules.CreateSchedule(ctx, api.CreateScheduleRequestObject{Body: &api.ScheduledRunCreate{
		RequestId: in.RequestID,
		Agent:     api.ScheduledRunAgentRef{Namespace: ns, Name: name},
		Config: api.ScheduledRunConfigInput{
			Name: in.Name, Schedule: *in.Schedule, TimeZone: in.TimeZone, Prompt: *in.Prompt,
			Paused: in.Paused, ExecutionTimeoutSeconds: in.ExecutionTimeoutSeconds,
		},
	}})
	if err != nil {
		return Result{}, scheduleFailure(err)
	}
	made, ok := resp.(api.CreateSchedule201JSONResponse)
	if !ok {
		return Result{}, failure("unavailable", "unexpected answer from the schedules service")
	}
	return scheduleResult("created", made.Body), nil
}

func (s *Server) scheduleUpdate(ctx context.Context, _ agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in struct {
		scheduleConfigFields
		ScheduleID string  `json:"schedule_id"`
		Etag       *string `json:"etag"`
	}
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	var err error
	if in.ScheduleID, err = text(in.ScheduleID, 1, 100); err != nil {
		return Result{}, err
	}
	if err := in.check(); err != nil {
		return Result{}, err
	}
	if in.Etag != nil && (strings.TrimSpace(*in.Etag) == "" || len(*in.Etag) > 100) {
		return Result{}, errValidation
	}
	if err := s.schedulesReady(); err != nil {
		return Result{}, err
	}
	if err := s.scheduleWriteGuard(ctx); err != nil {
		return Result{}, err
	}
	// The update replaces the whole config, so it is built on the schedule as it stands. kagent
	// compares the etag: one the caller read earlier makes a change in between a refusal, and with
	// none the etag is the one just read.
	cur, err := s.Schedules.GetSchedule(ctx, api.GetScheduleRequestObject{ScheduleId: in.ScheduleID})
	if err != nil {
		return Result{}, scheduleFailure(err)
	}
	got, ok := cur.(api.GetSchedule200JSONResponse)
	if !ok {
		return Result{}, failure("unavailable", "unexpected answer from the schedules service")
	}
	c := got.Body.Config
	body := api.ScheduledRunConfigInput{
		Name: &c.Name, Schedule: c.Schedule, TimeZone: &c.TimeZone, Prompt: c.Prompt,
		Paused: &c.Paused, ExecutionTimeoutSeconds: &c.ExecutionTimeoutSeconds,
	}
	if in.Name != nil {
		body.Name = in.Name
	}
	if in.Schedule != nil {
		body.Schedule = *in.Schedule
	}
	if in.TimeZone != nil {
		body.TimeZone = in.TimeZone
	}
	if in.Prompt != nil {
		body.Prompt = *in.Prompt
	}
	if in.Paused != nil {
		body.Paused = in.Paused
	}
	if in.ExecutionTimeoutSeconds != nil {
		body.ExecutionTimeoutSeconds = in.ExecutionTimeoutSeconds
	}
	etag := got.Body.Etag
	if in.Etag != nil {
		etag = strings.Trim(strings.TrimSpace(*in.Etag), `"`)
	}
	quoted := `"` + etag + `"`
	resp, err := s.Schedules.UpdateSchedule(ctx, api.UpdateScheduleRequestObject{
		ScheduleId: in.ScheduleID, Params: api.UpdateScheduleParams{IfMatch: &quoted}, Body: &body,
	})
	if err != nil {
		return Result{}, scheduleFailure(err)
	}
	done, ok := resp.(api.UpdateSchedule200JSONResponse)
	if !ok {
		return Result{}, failure("unavailable", "unexpected answer from the schedules service")
	}
	return scheduleResult("updated", done.Body), nil
}

func (s *Server) scheduleDelete(ctx context.Context, _ agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in struct {
		ScheduleID string `json:"schedule_id"`
	}
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	var err error
	if in.ScheduleID, err = text(in.ScheduleID, 1, 100); err != nil {
		return Result{}, err
	}
	if err := s.schedulesReady(); err != nil {
		return Result{}, err
	}
	if err := s.scheduleWriteGuard(ctx); err != nil {
		return Result{}, err
	}
	if _, err := s.Schedules.DeleteSchedule(ctx, api.DeleteScheduleRequestObject{ScheduleId: in.ScheduleID}); err != nil {
		return Result{}, scheduleFailure(err)
	}
	line := "deleted schedule " + in.ScheduleID
	return Result{Text: line, Structured: map[string]any{"id": in.ScheduleID, "deleted": true, "text": line}}, nil
}
