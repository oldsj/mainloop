package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/github"
)

// guard reads the rules on the project's default branch and records whether they guard it: a
// pull request and at least one required status check (docs/specs/agent-git.md). Agents push
// straight to GitHub, so that ruleset is what keeps them off the default branch; without one the
// project gets an attention item and the agent Git token is read-only. A repository whose plan has
// no rulesets is unguarded. Any other failure to read leaves the last answer in place: it is logged
// and read again at the next refresh, and never fails the metadata refresh it follows. A repository
// the owner exempted (GIT_RULESET_EXEMPT_REPOS) counts as guarded without a read.
func (s *Service) guard(ctx context.Context, p dbq.Project) (dbq.Project, error) {
	if p.DefaultBranch == "" {
		return p, nil
	}
	if s.RulesetExempt != nil && s.RulesetExempt(p.Owner, p.Name) {
		return s.recordGuard(ctx, p, true)
	}
	timeout := s.MetadataTimeout
	if timeout <= 0 {
		timeout = defaultMetadataTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rules, err := s.Remote.BranchRules(rctx, github.Repo{Owner: p.Owner, Name: p.Name}, p.DefaultBranch)
	switch {
	case errors.Is(err, github.ErrPlanUnavailable):
		rules, err = nil, nil
	case err != nil:
		s.Log.WarnContext(ctx, "default branch rules unavailable", "project_id", p.ID, "error", err.Error())
		return p, nil
	}
	return s.recordGuard(ctx, p, Guards(rules))
}

// recordGuard stores whether the project's default branch is guarded, writing only a change.
func (s *Service) recordGuard(ctx context.Context, p dbq.Project, guarded bool) (dbq.Project, error) {
	if p.DefaultBranchGuarded != nil && *p.DefaultBranchGuarded == guarded {
		return p, nil
	}
	out, err := dbq.New(s.Pool).SetProjectDefaultBranchGuarded(ctx, dbq.SetProjectDefaultBranchGuardedParams{
		ID: p.ID, UserID: s.OwnerID, DefaultBranchGuarded: &guarded,
	})
	if err != nil {
		return p, &writeError{fmt.Errorf("record the default branch guard: %w", err)}
	}
	return out, nil
}

// Guards reports whether a branch's active ruleset rules require a pull request and at least one
// status check, which is what keeps an agent's push off it.
func Guards(rules []github.BranchRule) bool {
	var pull, checks bool
	for _, r := range rules {
		switch {
		case r.Malformed:
		case r.Type == "pull_request":
			pull = true
		case r.Type == "required_status_checks":
			var p struct {
				Required []json.RawMessage `json:"required_status_checks"`
			}
			checks = checks || (json.Unmarshal(r.Parameters, &p) == nil && len(p.Required) > 0)
		}
	}
	return pull && checks
}
