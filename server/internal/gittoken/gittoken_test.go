package gittoken_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/github/githubtest"
	"github.com/oldsj/mainloop/server/internal/gittoken"
	"github.com/oldsj/mainloop/server/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

const owner = "owner-1"

func ptr[T any](v T) *T { return &v }

func row(o, n string, guarded *bool) dbq.ListAgentGitProjectsRow {
	return dbq.ListAgentGitProjectsRow{ID: o + "/" + n, Owner: o, Name: n, DefaultBranchGuarded: guarded}
}

func TestPlanCoversOneOwnerAndPushesOnlyWhenEveryProjectIsGuarded(t *testing.T) {
	yes, no := ptr(true), ptr(false)
	for name, tc := range map[string]struct {
		rows  []dbq.ListAgentGitProjectsRow
		repos []string
		write bool
		left  []string
	}{
		"no projects":            {nil, nil, false, nil},
		"all guarded":            {[]dbq.ListAgentGitProjectsRow{row("o", "b", yes), row("o", "a", yes)}, []string{"o/a", "o/b"}, true, nil},
		"one unguarded":          {[]dbq.ListAgentGitProjectsRow{row("o", "a", yes), row("o", "b", no)}, []string{"o/a", "o/b"}, false, nil},
		"one never read":         {[]dbq.ListAgentGitProjectsRow{row("o", "a", yes), row("o", "b", nil)}, []string{"o/a", "o/b"}, false, nil},
		"the larger owner":       {[]dbq.ListAgentGitProjectsRow{row("x", "a", no), row("O", "a", yes), row("o", "b", yes)}, []string{"O/a", "o/b"}, true, []string{"x/a"}},
		"a tie takes the first":  {[]dbq.ListAgentGitProjectsRow{row("z", "a", yes), row("b", "a", no)}, []string{"b/a"}, false, []string{"z/a"}},
		"other owners' branches": {[]dbq.ListAgentGitProjectsRow{row("o", "a", yes), row("o", "b", yes), row("x", "c", no)}, []string{"o/a", "o/b"}, true, []string{"x/c"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := gittoken.PlanFor(tc.rows)
			var got []string
			for _, r := range p.Repos {
				got = append(got, r.FullName())
			}
			if !slices.Equal(got, tc.repos) || p.Write != tc.write || !slices.Equal(p.Left, tc.left) {
				t.Fatalf("plan = %v write=%v left=%v; want %v write=%v left=%v", got, p.Write, p.Left, tc.repos, tc.write, tc.left)
			}
			want := gittoken.ReadPermissions
			if tc.write {
				want = gittoken.WritePermissions
			}
			if fmt.Sprint(p.Perms) != fmt.Sprint(want) {
				t.Fatalf("perms = %v, want %v", p.Perms, want)
			}
		})
	}
}

type mint struct {
	repos []string
	perms github.Permissions
}

type fakeMinter struct {
	mu    sync.Mutex
	mints []mint
	ttl   time.Duration
	err   error
	now   func() time.Time
}

func (f *fakeMinter) MintAgentToken(_ context.Context, repos []github.Repo, perms github.Permissions) (github.AgentToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return github.AgentToken{}, f.err
	}
	var names []string
	for _, r := range repos {
		names = append(names, r.FullName())
	}
	f.mints = append(f.mints, mint{names, perms})
	return github.AgentToken{Value: fmt.Sprintf("ghs_%d", len(f.mints)), ExpiresAt: f.now().Add(f.ttl)}, nil
}

type fakeStore struct {
	written []string
	err     error
}

func (s *fakeStore) Write(_ context.Context, token string) error {
	if s.err != nil {
		return s.err
	}
	s.written = append(s.written, token)
	return nil
}

// The refresher writes a token at once, again every half hour (sooner when GitHub's expires first),
// and at once when the projects or their guard change. A failed write is tried again next sweep.
func TestRefresherWritesOnDueOrChangeOnly(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t).Pool
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	m := &fakeMinter{ttl: time.Hour, now: now}
	s := &fakeStore{}
	r := &gittoken.Refresher{Pool: pool, OwnerID: owner, Minter: m, Store: s, Now: now}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	run := func() {
		t.Helper()
		if err := r.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}

	run()
	if len(m.mints) != 0 || len(s.written) != 0 {
		t.Fatal("minted with no project")
	}
	exec(`INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch, default_branch_guarded) VALUES
		('p1', $1, 'o', 'r', 'o/r', 'https://github.com/o/r', 'main', true),
		('p2', 'someone-else', 'o', 'x', 'o/x', 'https://github.com/o/x', 'main', false)`, owner)
	run()
	if len(m.mints) != 1 || !slices.Equal(m.mints[0].repos, []string{"o/r"}) || fmt.Sprint(m.mints[0].perms) != fmt.Sprint(gittoken.WritePermissions) ||
		!slices.Equal(s.written, []string{"ghs_1"}) {
		t.Fatalf("first refresh: mints %+v, written %v", m.mints, s.written)
	}
	at = at.Add(29 * time.Minute)
	run()
	if len(m.mints) != 1 {
		t.Fatal("refreshed before the half hour")
	}
	at = at.Add(time.Minute)
	run()
	if len(m.mints) != 2 {
		t.Fatal("not refreshed at the half hour")
	}

	// A project that loses its guard makes the next token read-only at once.
	exec(`UPDATE projects SET default_branch_guarded = false WHERE id = 'p1'`)
	run()
	if len(m.mints) != 3 || fmt.Sprint(m.mints[2].perms) != fmt.Sprint(gittoken.ReadPermissions) {
		t.Fatalf("unguarded: mints %+v", m.mints)
	}
	// A new project is covered at once.
	exec(`INSERT INTO projects (id, user_id, owner, name, full_name, html_url, default_branch, default_branch_guarded)
		VALUES ('p3', $1, 'o', 'a', 'o/a', 'https://github.com/o/a', 'main', true)`, owner)
	run()
	if len(m.mints) != 4 || !slices.Equal(m.mints[3].repos, []string{"o/a", "o/r"}) {
		t.Fatalf("new project: mints %+v", m.mints)
	}

	// A token GitHub gives a short life is replaced ten minutes before it ends.
	m.ttl = 15 * time.Minute
	at = at.Add(time.Hour)
	run()
	at = at.Add(5 * time.Minute)
	run()
	if len(m.mints) != 6 {
		t.Fatalf("short-lived token not replaced early: %d mints", len(m.mints))
	}

	// A failed write is not remembered as written.
	s.err = errors.New("forbidden")
	at = at.Add(time.Hour)
	if err := r.Refresh(ctx); err == nil {
		t.Fatal("a failed write passed")
	}
	s.err = nil
	run()
	if len(m.mints) != 8 || s.written[len(s.written)-1] != "ghs_8" {
		t.Fatalf("not retried after a failed write: %d mints, written %v", len(m.mints), s.written)
	}
}

// The store sets the raw token and its Git Basic form on the existing Secret and keeps the rest; a
// missing Secret is an error, since the Role cannot create one.
func TestSecretStoreUpdatesBothKeys(t *testing.T) {
	ctx := context.Background()
	cl := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mainloop-github-token", Namespace: "kagent", Labels: map[string]string{"keep": "me"}},
		Data:       map[string][]byte{"other": []byte("x")},
	})
	s := &gittoken.SecretStore{Client: cl, Namespace: "kagent", Name: "mainloop-github-token", Key: "token", BasicKey: "git-basic"}
	for _, tok := range []string{"ghs_1", "ghs_2"} {
		if err := s.Write(ctx, tok); err != nil {
			t.Fatal(err)
		}
	}
	got, err := cl.CoreV1().Secrets("kagent").Get(ctx, "mainloop-github-token", metav1.GetOptions{})
	if err != nil || string(got.Data["token"]) != "ghs_2" || string(got.Data["other"]) != "x" || got.Labels["keep"] != "me" {
		t.Fatalf("secret = %+v, %v", got, err)
	}
	// base64("x-access-token:ghs_2"), GitHub's Basic form for an App token over Git.
	if b := string(got.Data["git-basic"]); b != "eC1hY2Nlc3MtdG9rZW46Z2hzXzI=" || b != gittoken.BasicCredential("ghs_2") {
		t.Fatalf("git-basic = %q", b)
	}
	missing := &gittoken.SecretStore{Client: cl, Namespace: "kagent", Name: "absent", Key: "token"}
	if err := missing.Write(ctx, "ghs_3"); !errors.Is(err, gittoken.ErrSecretMissing) {
		t.Fatalf("missing Secret: %v", err)
	}
}

// The App mints one token for several repositories of one installation, with exactly the plan's
// permissions, through the request allowlist.
func TestAppMintsOneTokenForSeveralRepositories(t *testing.T) {
	gh := githubtest.New(t)
	for _, n := range []string{"a", "b"} {
		gh.AddRepo(githubtest.Repository{Owner: "o", Name: n, DefaultBranch: "main", Installation: 7})
	}
	gh.AddRepo(githubtest.Repository{Owner: "p", Name: "c", DefaultBranch: "main"})
	app, err := github.NewApp(github.Options{AppID: fmt.Sprint(githubtest.AppID), PrivateKey: githubtest.PrivateKey(), BaseURL: gh.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tok, err := app.MintAgentToken(ctx, []github.Repo{{Owner: "o", Name: "b"}, {Owner: "o", Name: "a"}}, gittoken.WritePermissions)
	if err != nil || tok.Value == "" || !tok.ExpiresAt.After(time.Now()) {
		t.Fatalf("token = %+v, %v", tok, err)
	}
	mints := gh.Mints()
	if len(mints) != 1 || mints[0].InstallationID != 7 || !slices.Equal(mints[0].Repositories, []string{"a", "b"}) ||
		fmt.Sprint(mints[0].Permissions) != fmt.Sprint(map[string]string{"contents": "write", "workflows": "write"}) {
		t.Fatalf("mints = %+v", mints)
	}
	if _, err := app.MintAgentToken(ctx, []github.Repo{{Owner: "o", Name: "a"}, {Owner: "p", Name: "c"}}, gittoken.ReadPermissions); !errors.Is(err, github.ErrAgentTokenScope) {
		t.Fatalf("two owners: %v", err)
	}
	if _, err := app.MintAgentToken(ctx, nil, gittoken.ReadPermissions); !errors.Is(err, github.ErrAgentTokenScope) {
		t.Fatalf("no repositories: %v", err)
	}
}
