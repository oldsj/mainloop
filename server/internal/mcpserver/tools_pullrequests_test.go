package mcpserver_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth/authtest"
	"github.com/oldsj/mainloop/server/internal/ci"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/github/githubtest"
	"github.com/oldsj/mainloop/server/internal/issues"
	"github.com/oldsj/mainloop/server/internal/mcpserver"
	"github.com/oldsj/mainloop/server/internal/merge"
	"github.com/oldsj/mainloop/server/internal/prs"
	"github.com/oldsj/mainloop/server/internal/reconcile"
)

const (
	prTip   = "1111111111111111111111111111111111111111"
	mergeIt = "/repos/o/n/pulls/1/merge"
)

type prHarness struct {
	*harness
	fake *githubtest.Server
	pool *pgxpool.Pool
}

// newPRHarness serves the pull-request tools over a fake GitHub with one repository, and runs the
// creation and merge loops that the API process would run.
func newPRHarness(t *testing.T) *prHarness {
	t.Helper()
	fake := githubtest.New(t)
	fake.AddRepo(githubtest.Repository{
		Owner: "o", Name: "n", ID: 7, Branches: map[string]string{"feature": prTip},
		PullRequests: []githubtest.PullRequest{{
			Number: 1, Title: "Add a thing", HeadRef: "feature", HeadSHA: prTip,
			Files: []githubtest.File{{Filename: "server/a.go", Additions: 1}},
		}},
		Suites: map[string][]githubtest.CheckSuite{prTip: {{ID: 1, AppID: 9, Conclusion: "success"}}},
		Runs:   map[string][]githubtest.CheckRun{prTip: {{ID: 1, AppID: 9, Name: "ci", Conclusion: "success"}}},
	})
	app, err := github.NewApp(github.Options{AppID: fmt.Sprint(githubtest.AppID), PrivateKey: githubtest.PrivateKey(), BaseURL: fake.URL})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &prHarness{fake: fake}
	h.harness = buildHarness(t, true, false, func(srv *mcpserver.Server, pool *pgxpool.Pool) {
		h.pool = pool
		srv.CI = ci.NewService(pool, app)
		srv.PRs = &prs.Service{Pool: pool, GitHub: app, Log: log, Settle: 5 * time.Second, Recheck: 10 * time.Millisecond, Ceiling: 20 * time.Millisecond}
		srv.Issues = issues.NewService(pool, app, log)
		srv.Merge = merge.NewService(pool, app, log)
		r := reconcile.NewRunner(pool, log, nil)
		pl := srv.PRs.Loop()
		pl.Interval = 10 * time.Millisecond
		r.Add(pl)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = r.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
	})
	return h
}

// seedProject makes the project and puts an agent in it.
func (h *prHarness) seedAgent(t *testing.T, mut func(*authtest.Agent)) authtest.Seeded {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch)
		VALUES ('p1', 'owner', 'o', 'n', 'o/n', 'https://x', 'main') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	a := authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace}
	if mut != nil {
		mut(&a)
	}
	s := h.env.Seed(t, a)
	if _, err := h.pool.Exec(context.Background(), `UPDATE sessions SET project_id = 'p1', branch_name = 'feature' WHERE id = $1`, s.SessionID); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBothSurfacesListTheMergeToolsByRoute(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	want := []string{
		"check_status", "comment_pull_request", "forget", "get_issue", "get_pull_request", "get_pull_request_merge_status", "get_verification", "list_dependabot_alerts",
		"merge_pull_request", "open_pull_request", "owner_memory", "project_context", "remember", "share_file", "watch_checks", "whoami",
	}
	if got := h.list(t, mcpserver.PathOrdinary, a.Token); !slices.Equal(got, want) {
		t.Errorf("/mcp lists %v, want %v", got, want)
	}
	// The approval surface serves the one tool that executes an approved merge, alone.
	want = []string{"merge_pull_request_with_approval"}
	if got := h.list(t, mcpserver.PathApproval, a.Token); !slices.Equal(got, want) {
		t.Errorf("/mcp/merge-approval lists %v, want %v", got, want)
	}
}

func TestOpenPullRequestOnceAndReplay(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	args := map[string]any{
		"project_id": "p1", "branch": "feature", "expected_sha": prTip, "title": "Add a thing", "body": "Because.", "request_id": "o1",
	}
	// The branch already has pull request #1, so the open adopts it rather than POSTing a second.
	w, first := h.call(mcpserver.PathOrdinary, a.Token, "open_pull_request", args)
	sc := first.Result.StructuredContent
	if w.Code != http.StatusOK || first.Result.IsError || sc["state"] != "created" || sc["pr_number"] != float64(1) {
		t.Fatalf("open = %d %s", w.Code, w.Body)
	}
	_, again := h.call(mcpserver.PathOrdinary, a.Token, "open_pull_request", args)
	if again.Result.IsError || again.Result.StructuredContent["id"] != sc["id"] {
		t.Errorf("replay = %v", again.Result.StructuredContent)
	}
	if n := h.fake.Count("POST", "/repos/o/n/pulls"); n != 0 {
		t.Errorf("POSTs = %d, want 0", n)
	}
	changed := map[string]any{
		"project_id": "p1", "branch": "feature", "expected_sha": prTip, "title": "Other", "body": "", "request_id": "o1",
	}
	if _, r := h.call(mcpserver.PathOrdinary, a.Token, "open_pull_request", changed); !r.Result.IsError || r.text() != "[request_payload_conflict] this request_id was used with other arguments" {
		t.Errorf("changed arguments = %v %q", r.Result.IsError, r.text())
	}
}

func TestProjectAuthorityFailsClosed(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	bare := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	open := map[string]any{"project_id": "p1", "branch": "feature", "expected_sha": prTip, "title": "t", "body": "", "request_id": "x"}
	merge := map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": prTip}
	for _, tok := range []string{bare.Token} {
		if _, r := h.call(mcpserver.PathOrdinary, tok, "open_pull_request", open); !r.Result.IsError || r.text()[:11] != "[forbidden]" {
			t.Errorf("open without a project = %q", r.text())
		}
		if _, r := h.call(mcpserver.PathOrdinary, tok, "merge_pull_request", merge); !r.Result.IsError || r.text()[:11] != "[forbidden]" {
			t.Errorf("merge without a project = %q", r.text())
		}
	}
	open["project_id"] = "other"
	if _, r := h.call(mcpserver.PathOrdinary, a.Token, "open_pull_request", open); !r.Result.IsError || r.text()[:11] != "[forbidden]" {
		t.Errorf("open in another project = %q", r.text())
	}
	// Bad arguments are validation errors before anything is read.
	merge["expected_sha"] = "nope"
	if _, r := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", merge); !r.Result.IsError || r.text() != "[validation] invalid tool arguments" {
		t.Errorf("bad sha = %q", r.text())
	}
}

// merge_pull_request merges an auto-policy PR only when the expected SHA is the head and every
// check on that exact head is green, once; a repeat answers merged without a second PUT.
func TestMergeOnlyAnExactGreenHead(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	args := map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": prTip}

	_, st := h.call(mcpserver.PathOrdinary, a.Token, "get_pull_request_merge_status", map[string]any{"project_id": "p1", "pr_number": 1})
	if sc := st.Result.StructuredContent; st.Result.IsError || sc["state"] != "open" || sc["ci_state"] != "green" || sc["merge_policy"] != "auto" || sc["head_sha"] != prTip {
		t.Fatalf("status = %v %q", sc, st.text())
	}
	_, done := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", args)
	if done.Result.IsError || done.Result.StructuredContent["state"] != "merged" || done.Result.StructuredContent["merge_sha"] == nil {
		t.Fatalf("merge = %v %q", done.Result.StructuredContent, done.text())
	}
	_, again := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", args)
	if again.Result.IsError || again.Result.StructuredContent["state"] != "merged" || h.fake.Count("PUT", mergeIt) != 1 {
		t.Errorf("repeat = %v, PUTs %d", again.Result.StructuredContent, h.fake.Count("PUT", mergeIt))
	}
	_, st = h.call(mcpserver.PathOrdinary, a.Token, "get_pull_request_merge_status", map[string]any{"project_id": "p1", "pr_number": 1})
	if st.Result.IsError || st.Result.StructuredContent["state"] != "merged" {
		t.Errorf("status after = %v %q", st.Result.StructuredContent, st.text())
	}
}

func TestMergeRefusesAStaleOrNotGreenHead(t *testing.T) {
	const moved = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name string
		mut  func(*githubtest.Repository)
		want string
	}{
		{"stale head", func(r *githubtest.Repository) {
			r.PullRequests[0].HeadSHA = moved
			r.Runs[moved], r.Suites[moved] = r.Runs[prTip], r.Suites[prTip]
		}, "[stale_head]"},
		{"red head", func(r *githubtest.Repository) {
			r.Runs[prTip] = []githubtest.CheckRun{{ID: 1, AppID: 9, Name: "ci", Conclusion: "failure"}}
			r.Suites[prTip] = []githubtest.CheckSuite{{ID: 1, AppID: 9, Conclusion: "failure"}}
		}, "[checks_failed]"},
		{"running head", func(r *githubtest.Repository) {
			r.Runs[prTip] = []githubtest.CheckRun{{ID: 1, AppID: 9, Name: "ci", Status: "in_progress"}}
			r.Suites[prTip] = []githubtest.CheckSuite{{ID: 1, AppID: 9, Status: "in_progress"}}
		}, "[checks_pending]"},
		{"no checks", func(r *githubtest.Repository) {
			delete(r.Runs, prTip)
			delete(r.Suites, prTip)
		}, "[no_checks]"},
		{"draft", func(r *githubtest.Repository) { r.PullRequests[0].Draft = true }, "[draft]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPRHarness(t)
			a := h.seedAgent(t, nil)
			h.fake.Update("o", "n", tc.mut)
			_, r := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": prTip})
			if !r.Result.IsError || !strings.HasPrefix(r.text(), tc.want) || h.fake.Count("PUT", mergeIt) != 0 {
				t.Errorf("merge = %q, PUTs %d", r.text(), h.fake.Count("PUT", mergeIt))
			}
		})
	}
}

// Under the approval policy merge_pull_request refuses, and only the approval surface's tool, which
// kagent puts behind the owner's requireApproval card, merges the exact green head.
func TestApprovalPolicyMergesThroughTheApprovalCardTool(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	if _, err := h.pool.Exec(context.Background(), `UPDATE projects SET merge_policy = 'approval' WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": prTip}
	_, v := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", args)
	if !v.Result.IsError || !strings.HasPrefix(v.text(), "[approval_required]") || h.fake.Count("PUT", mergeIt) != 0 {
		t.Fatalf("merge under approval = %q", v.text())
	}
	// The ordinary surface has no such tool.
	if _, bad := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request_with_approval", args); bad.Error == nil && !bad.Result.IsError {
		t.Error("the ordinary surface ran the approval tool")
	}
	stale := map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": "3333333333333333333333333333333333333333"}
	if _, r := h.call(mcpserver.PathApproval, a.Token, "merge_pull_request_with_approval", stale); !r.Result.IsError || !strings.HasPrefix(r.text(), "[stale_head]") {
		t.Errorf("approved stale head = %q", r.text())
	}
	_, done := h.call(mcpserver.PathApproval, a.Token, "merge_pull_request_with_approval", args)
	if done.Result.IsError || done.Result.StructuredContent["state"] != "merged" || h.fake.Count("PUT", mergeIt) != 1 {
		t.Fatalf("approved merge = %v %q", done.Result.StructuredContent, done.text())
	}
}

// otherProjectAgent seeds an agent of the same owner that is bound to a different project, or to none.
func (h *prHarness) otherProjectAgent(t *testing.T, project string) authtest.Seeded {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), `INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch)
		VALUES ('p2', 'owner', 'o', 'other', 'o/other', 'https://x', 'main') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	s := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleAgent, Grant: dbstate.GrantWorkspace})
	if project != "" {
		if _, err := h.pool.Exec(context.Background(), `UPDATE sessions SET project_id = $2 WHERE id = $1`, s.SessionID, project); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestMergeToolsMustBeProjectScoped(t *testing.T) {
	h := newPRHarness(t)
	h.seedAgent(t, nil)
	status := map[string]any{"project_id": "p1", "pr_number": 1}
	call := map[string]any{"project_id": "p1", "pr_number": 1, "expected_sha": prTip}
	for name, project := range map[string]string{"another project": "p2", "no project": ""} {
		o := h.otherProjectAgent(t, project)
		if _, r := h.call(mcpserver.PathOrdinary, o.Token, "get_pull_request_merge_status", status); !r.Result.IsError || r.text()[:11] != "[forbidden]" {
			t.Errorf("status from %s = %v %q", name, r.Result.StructuredContent, r.text())
		}
		if _, r := h.call(mcpserver.PathApproval, o.Token, "merge_pull_request_with_approval", call); !r.Result.IsError || r.text()[:11] != "[forbidden]" {
			t.Errorf("approval from %s = %v %q", name, r.Result.StructuredContent, r.text())
		}
	}
	if n := h.fake.Count("PUT", mergeIt); n != 0 {
		t.Fatalf("PUTs = %d", n)
	}
}

// The main thread merges by repository and PR number without a head sha; workspace sessions still
// give their project_id and the exact head.
func TestMainMergesByRepositoryAndNumber(t *testing.T) {
	h := newPRHarness(t)
	a := h.seedAgent(t, nil)
	for _, args := range []map[string]any{
		{"project_id": "p1", "pr_number": 1},
		{"repository": "o/n", "pr_number": 1, "expected_sha": prTip},
	} {
		if _, r := h.call(mcpserver.PathOrdinary, a.Token, "merge_pull_request", args); !r.Result.IsError || r.text() != "[validation] invalid tool arguments" {
			t.Errorf("workspace %v = %q", args, r.text())
		}
	}
	main := h.env.Seed(t, authtest.Agent{Role: dbstate.RoleMain, Grant: dbstate.GrantCoordination})
	both := map[string]any{"project_id": "p1", "repository": "o/n", "pr_number": 1}
	if _, r := h.call(mcpserver.PathOrdinary, main.Token, "merge_pull_request", both); !r.Result.IsError || r.text() != "[validation] invalid tool arguments" {
		t.Errorf("project and repository = %q", r.text())
	}
	_, done := h.call(mcpserver.PathOrdinary, main.Token, "merge_pull_request", map[string]any{"repository": "O/N", "pr_number": 1})
	if done.Result.IsError || done.Result.StructuredContent["state"] != "merged" || h.fake.Count("PUT", mergeIt) != 1 {
		t.Fatalf("main merge = %v %q", done.Result.StructuredContent, done.text())
	}
}
