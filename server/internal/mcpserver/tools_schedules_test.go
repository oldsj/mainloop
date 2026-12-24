package mcpserver_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/kagent/kagenttest"
	"github.com/oldsj/mainloop/server/internal/mcpserver"
	"github.com/oldsj/mainloop/server/internal/providers"
	"github.com/oldsj/mainloop/server/internal/schedules"
)

type scheduleHarness struct {
	*harness
	pool *pgxpool.Pool
	srv  *kagenttest.Server
}

// newScheduleHarness serves the schedule tools over the real schedules service and a fake kagent
// that has one Agent, kagent/claude, which this deployment owns.
func newScheduleHarness(t *testing.T) *scheduleHarness {
	t.Helper()
	srv := kagenttest.New()
	t.Cleanup(srv.Close)
	srv.AddAgent("kagent", "claude")
	srv.AddAgent("kagent", "stranger")
	h := &scheduleHarness{srv: srv}
	h.harness = buildHarness(t, false, false, func(s *mcpserver.Server, pool *pgxpool.Pool) {
		h.pool = pool
		if _, err := pool.Exec(context.Background(), `INSERT INTO kagent_agents (namespace, name) VALUES ('kagent', 'claude')`); err != nil {
			t.Fatal(err)
		}
		kc, err := kagent.New(kagent.Config{GatewayURL: srv.URL, UserID: "mainloop"})
		if err != nil {
			t.Fatal(err)
		}
		s.Schedules = schedules.NewAPI(&schedules.Service{Pool: pool, Kagent: kc, OwnerID: "owner"})
	})
	return h
}

func (h *scheduleHarness) main(t *testing.T) authtest.Seeded {
	t.Helper()
	return h.env.Seed(t, authtest.Agent{
		Role: dbstate.RoleMain, Grant: dbstate.GrantCoordination, AgentNamespace: "kagent", AgentName: "claude",
	})
}

func TestScheduleToolsCreateListUpdateDelete(t *testing.T) {
	h := newScheduleHarness(t)
	a := h.main(t)

	// Create defaults the Agent to the caller's own and starts the schedule active.
	_, r := h.call(ordinary, a.Token, "schedule_create", map[string]any{
		"request_id": "r1", "name": "heartbeat", "schedule": "*/2 * * * *", "prompt": "say hello",
	})
	sc := r.Result.StructuredContent
	if r.Result.IsError || sc["id"] == "" || sc["agent_namespace"] != "kagent" || sc["agent_name"] != "claude" ||
		sc["schedule"] != "*/2 * * * *" || sc["paused"] != false || sc["prompt"] != "say hello" || sc["etag"] == "" {
		t.Fatalf("schedule_create = %v %q", sc, r.text())
	}
	id, etag := sc["id"].(string), sc["etag"].(string)

	// The same request_id returns the same schedule; with other arguments it conflicts.
	_, again := h.call(ordinary, a.Token, "schedule_create", map[string]any{
		"request_id": "r1", "name": "heartbeat", "schedule": "*/2 * * * *", "prompt": "say hello",
	})
	if again.Result.IsError || again.Result.StructuredContent["id"] != id {
		t.Fatalf("replay = %v %q", again.Result.StructuredContent, again.text())
	}
	_, clash := h.call(ordinary, a.Token, "schedule_create", map[string]any{
		"request_id": "r1", "schedule": "*/3 * * * *", "prompt": "say hello",
	})
	if !clash.Result.IsError || !strings.HasPrefix(clash.text(), "[conflict] ") {
		t.Errorf("clashing request_id = %v %q", clash.Result.IsError, clash.text())
	}

	// List shows it, with a prompt preview and no full prompt.
	_, l := h.call(ordinary, a.Token, "schedule_list", map[string]any{})
	items, _ := l.Result.StructuredContent["schedules"].([]any)
	if l.Result.IsError || len(items) != 1 || l.Result.StructuredContent["next_page_token"] != nil {
		t.Fatalf("schedule_list = %v %q", l.Result.StructuredContent, l.text())
	}
	item := items[0].(map[string]any)
	if item["id"] != id || item["prompt_preview"] != "say hello" || item["prompt"] != nil {
		t.Errorf("listed schedule = %v", item)
	}

	// Update changes only what is named: pausing keeps the cron line and prompt.
	_, up := h.call(ordinary, a.Token, "schedule_update", map[string]any{"schedule_id": id, "paused": true})
	got := up.Result.StructuredContent
	if up.Result.IsError || got["paused"] != true || got["schedule"] != "*/2 * * * *" || got["prompt"] != "say hello" ||
		got["name"] != "heartbeat" || got["etag"] == etag {
		t.Fatalf("schedule_update = %v %q", got, up.text())
	}

	// The etag from before the update is stale now.
	_, stale := h.call(ordinary, a.Token, "schedule_update", map[string]any{"schedule_id": id, "paused": false, "etag": etag})
	if !stale.Result.IsError || !strings.HasPrefix(stale.text(), "[stale_etag] ") {
		t.Errorf("stale etag = %v %q", stale.Result.IsError, stale.text())
	}
	// The fresh one, quoted or not, works.
	_, ok := h.call(ordinary, a.Token, "schedule_update", map[string]any{
		"schedule_id": id, "schedule": "*/5 * * * *", "paused": false, "etag": `"` + got["etag"].(string) + `"`,
	})
	if ok.Result.IsError || ok.Result.StructuredContent["schedule"] != "*/5 * * * *" || ok.Result.StructuredContent["paused"] != false {
		t.Errorf("update with the fresh etag = %v %q", ok.Result.StructuredContent, ok.text())
	}

	// Delete removes it, and deleting again is fine.
	for range 2 {
		_, d := h.call(ordinary, a.Token, "schedule_delete", map[string]any{"schedule_id": id})
		if d.Result.IsError || d.Result.StructuredContent["deleted"] != true {
			t.Fatalf("schedule_delete = %v %q", d.Result.StructuredContent, d.text())
		}
	}
	_, empty := h.call(ordinary, a.Token, "schedule_list", map[string]any{})
	if items, _ := empty.Result.StructuredContent["schedules"].([]any); len(items) != 0 {
		t.Errorf("after delete, list = %v", items)
	}
	_, gone := h.call(ordinary, a.Token, "schedule_update", map[string]any{"schedule_id": id, "paused": true})
	if !gone.Result.IsError || !strings.HasPrefix(gone.text(), "[not_found] ") {
		t.Errorf("update of a deleted schedule = %v %q", gone.Result.IsError, gone.text())
	}
}

func TestScheduleCreateRefusals(t *testing.T) {
	h := newScheduleHarness(t)
	a := h.main(t)
	create := func(args map[string]any) rpc {
		t.Helper()
		_, r := h.call(ordinary, a.Token, "schedule_create", args)
		return r
	}
	base := func() map[string]any {
		return map[string]any{"request_id": "x", "schedule": "0 9 * * *", "prompt": "report"}
	}

	// An Agent that is not this deployment's is forbidden, not silently scheduled.
	args := base()
	args["agent_namespace"], args["agent_name"] = "kagent", "stranger"
	if r := create(args); !r.Result.IsError || !strings.HasPrefix(r.text(), "[forbidden] ") {
		t.Errorf("foreign Agent = %v %q", r.Result.IsError, r.text())
	}
	// One half of an Agent name is not enough.
	args = base()
	args["agent_name"] = "claude"
	if r := create(args); !r.Result.IsError || !strings.HasPrefix(r.text(), "[validation] ") {
		t.Errorf("half an Agent = %v %q", r.Result.IsError, r.text())
	}
	// An invalid cron line is refused by the schedule service.
	args = base()
	args["schedule"] = "@daily"
	if r := create(args); !r.Result.IsError || !strings.HasPrefix(r.text(), "[validation] ") {
		t.Errorf("macro = %v %q", r.Result.IsError, r.text())
	}
	// Schema bounds: a blank prompt and an unknown field.
	args = base()
	args["prompt"] = "   "
	if r := create(args); !r.Result.IsError || r.text() != "[validation] invalid tool arguments" {
		t.Errorf("blank prompt = %v %q", r.Result.IsError, r.text())
	}
	args = base()
	args["cron"] = "x"
	if r := create(args); !r.Result.IsError || r.text() != "[validation] invalid tool arguments" {
		t.Errorf("unknown field = %v %q", r.Result.IsError, r.text())
	}
	// Nothing above made a schedule.
	_, l := h.call(ordinary, a.Token, "schedule_list", map[string]any{})
	if items, _ := l.Result.StructuredContent["schedules"].([]any); len(items) != 0 {
		t.Errorf("refused creates left %v", items)
	}

	// An actor that does not know its own Agent must name one.
	other := newScheduleHarness(t)
	nameless := other.env.Seed(t, authtest.Agent{Role: dbstate.RoleMain, Grant: dbstate.GrantCoordination})
	h = other
	_, r := h.call(ordinary, nameless.Token, "schedule_create", base())
	if !r.Result.IsError || !strings.HasPrefix(r.text(), "[validation] ") {
		t.Errorf("no Agent = %v %q", r.Result.IsError, r.text())
	}
}

func TestScheduleToolsAreMainOnly(t *testing.T) {
	h := newScheduleHarness(t)
	main := h.main(t)
	sup := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleSupervisor, Grant: dbstate.GrantCoordination, Parent: main.SessionID})
	ws := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	for name, token := range map[string]string{"supervisor": sup.Token, "workspace agent": ws.Token} {
		for _, tool := range h.list(t, ordinary, token) {
			if strings.HasPrefix(tool, "schedule_") {
				t.Errorf("%s is offered %s", name, tool)
			}
		}
		_, r := h.call(ordinary, token, "schedule_list", map[string]any{})
		if !r.Result.IsError && r.Error == nil {
			t.Errorf("%s called schedule_list", name)
		}
	}
}

func TestScheduleToolsAnswerUnavailableWithoutAService(t *testing.T) {
	h := newHarness(t, false)
	a := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleMain, Grant: dbstate.GrantCoordination})
	_, r := h.call(ordinary, a.Token, "schedule_list", map[string]any{})
	if !r.Result.IsError || r.text() != "[unavailable] scheduled runs are not available" {
		t.Errorf("schedule_list = %v %q", r.Result.IsError, r.text())
	}
}

// An Agent only the owner can start is refused, for a new schedule and for a change to one the
// owner made: the prompt would carry another thread's text to it.
func TestScheduleToolsRefuseOwnerOnlyAgent(t *testing.T) {
	h := newScheduleHarness(t)
	a := h.main(t)
	create := map[string]any{
		"request_id": "r1", "schedule": "0 7 * * *", "prompt": "hello", "agent_namespace": "kagent", "agent_name": "claude",
	}
	_, made := h.call(ordinary, a.Token, "schedule_create", create)
	if made.Result.IsError {
		t.Fatal(made.text())
	}
	cfg, err := config.Parse(map[string]string{"AGENT_TOKEN_KEY": "k", "FRONTEND_DOMAIN": "mainloop.test", "MAINLOOP_API_HOSTS": "api.test"})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Kagent.ProviderProfiles = []config.ProviderProfile{{
		ID: "private", DisplayName: "Private", RuntimeAdapter: "kagent", NativeProvider: "claude", ConfigurationRevision: "v1",
		Enabled: true, Agents: map[string]config.AgentRef{"agent": {Namespace: "kagent", Name: "claude"}},
	}}
	reg, err := providers.NewRegistry(cfg.Kagent)
	if err != nil {
		t.Fatal(err)
	}
	h.server.Providers = reg

	create["request_id"] = "r2"
	_, r := h.call(ordinary, a.Token, "schedule_create", create)
	if !r.Result.IsError || !strings.HasPrefix(r.text(), "[forbidden] ") {
		t.Errorf("schedule_create on an owner-only Agent = %v %q", r.Result.IsError, r.text())
	}
	_, r = h.call(ordinary, a.Token, "schedule_update", map[string]any{
		"schedule_id": made.Result.StructuredContent["id"], "prompt": "something else",
	})
	if !r.Result.IsError || !strings.HasPrefix(r.text(), "[forbidden] ") {
		t.Errorf("schedule_update on an owner-only Agent = %v %q", r.Result.IsError, r.text())
	}
}
