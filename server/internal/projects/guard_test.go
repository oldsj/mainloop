package projects_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/github/githubtest"
	"github.com/oldsj/mainloop/server/internal/projects"
)

func guardedOf(t *testing.T, svc *projects.Service, id string) *bool {
	t.Helper()
	p, err := svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p.DefaultBranchGuarded
}

func guardingRules() []githubtest.Rule {
	return []githubtest.Rule{{Type: "pull_request", Parameters: `{"required_approving_review_count":0}`}, {Type: "required_status_checks", RequiredChecks: []string{"ci"}}}
}

// A default branch whose ruleset requires a pull request and a status check is guarded; one without
// is not, and the refresh records each.
func TestRefreshRecordsWhetherTheDefaultBranchIsGuarded(t *testing.T) {
	ctx := context.Background()
	fake, remote := newGitHub(t)
	fake.Update("oldsj", "mainloop", func(r *githubtest.Repository) { r.Rules = guardingRules() })
	svc := newService(t, remote, false)
	p, err := svc.Import(ctx, "oldsj/mainloop")
	if err != nil {
		t.Fatal(err)
	}
	if g := guardedOf(t, svc, p.ID); g == nil || !*g {
		t.Fatalf("guarded = %v, want true", g)
	}

	// The ruleset loses its check: the next refresh records the branch as unguarded.
	fake.Update("oldsj", "mainloop", func(r *githubtest.Repository) { r.Rules = guardingRules()[:1] })
	if _, err := svc.Pool.Exec(ctx, `UPDATE projects SET metadata_updated_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.MetadataSweep().Run(ctx); err != nil {
		t.Fatal(err)
	}
	if g := guardedOf(t, svc, p.ID); g == nil || *g {
		t.Fatalf("guarded = %v, want false", g)
	}
}

// No rules, or a plan without rulesets, is unguarded. A read that fails otherwise leaves the last
// answer, and the metadata refresh still lands.
func TestGuardWithoutRulesAndOnAFailedRead(t *testing.T) {
	ctx := context.Background()
	fake, remote := newGitHub(t)
	svc := newService(t, remote, false)
	p, err := svc.Import(ctx, "oldsj/mainloop")
	if err != nil || p.DefaultBranch != "trunk" {
		t.Fatalf("%+v %v", p, err)
	}
	if g := guardedOf(t, svc, p.ID); g == nil || *g {
		t.Fatalf("no rules: guarded = %v, want false", g)
	}

	fake.Update("oldsj", "mainloop", func(r *githubtest.Repository) {
		r.Rules = guardingRules()
		r.RulesStatus = http.StatusInternalServerError
	})
	if _, err := svc.Pool.Exec(ctx, `UPDATE projects SET metadata_updated_at = now() - interval '1 hour' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.MetadataSweep().Run(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, p.ID)
	if err != nil || got.DefaultBranchGuarded == nil || *got.DefaultBranchGuarded || !got.MetadataUpdatedAt.After(*p.MetadataUpdatedAt) {
		t.Fatalf("after a failed rules read: %+v %v", got, err)
	}
}

// An exempted repository (GIT_RULESET_EXEMPT_REPOS) counts as guarded without a ruleset, even when
// its plan refuses the rules read; every other repository still needs one.
func TestGuardExemptRepositoryCountsAsGuarded(t *testing.T) {
	ctx := context.Background()
	fake, remote := newGitHub(t)
	fake.Update("oldsj", "mainloop", func(r *githubtest.Repository) { r.RulesStatus = http.StatusForbidden })
	svc := newService(t, remote, false)
	svc.RulesetExempt = func(owner, name string) bool { return owner == "oldsj" && name == "mainloop" }
	p, err := svc.Import(ctx, "oldsj/mainloop")
	if err != nil {
		t.Fatal(err)
	}
	if g := guardedOf(t, svc, p.ID); g == nil || !*g {
		t.Fatalf("exempt: guarded = %v, want true", g)
	}
}

func TestGuardsNeedsAPullRequestAndAStatusCheck(t *testing.T) {
	pull := github.BranchRule{Type: "pull_request", Parameters: []byte(`{}`)}
	checks := github.BranchRule{Type: "required_status_checks", Parameters: []byte(`{"required_status_checks":[{"context":"ci"}],"strict_required_status_checks_policy":false}`)}
	none := github.BranchRule{Type: "required_status_checks", Parameters: []byte(`{"required_status_checks":[],"strict_required_status_checks_policy":false}`)}
	for name, tc := range map[string]struct {
		rules []github.BranchRule
		want  bool
	}{
		"both":                 {[]github.BranchRule{pull, checks}, true},
		"both with extras":     {[]github.BranchRule{{Type: "deletion"}, checks, {Malformed: true}, pull}, true},
		"pull request only":    {[]github.BranchRule{pull}, false},
		"checks only":          {[]github.BranchRule{checks}, false},
		"an empty check list":  {[]github.BranchRule{pull, none}, false},
		"no rules":             {nil, false},
		"malformed rules only": {[]github.BranchRule{{Malformed: true}}, false},
	} {
		if got := projects.Guards(tc.rules); got != tc.want {
			t.Errorf("%s: Guards = %v, want %v", name, got, tc.want)
		}
	}
}
