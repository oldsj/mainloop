// Package merge merges a project's pull requests for its agents. A merge is one exact-head check:
// the pull request's head is the commit the agent named, every CI check on that commit is green
// (the ci package's per-SHA reading, the same judgment check_status shows), and GitHub's merge is
// sent with that SHA, so a head that moves in between is refused by GitHub itself.
//
// The project's merge policy decides who may ask: under auto any agent with authority over the
// project merges with merge_pull_request; under approval only merge_pull_request_with_approval
// merges, and kagent puts that tool behind the owner's requireApproval card before the call reaches
// Mainloop. Nothing is stored: a merge whose outcome is not known is settled by reading the pull
// request again, never by sending the merge a second time.
package merge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/ci"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/github"
)

// ErrNotFound means the project or the pull request is not the owner's.
var ErrNotFound = errors.New("merge: not found")

// Refusal is a merge Mainloop refused. Code is stable; the agent acts on it.
type Refusal struct{ Code, Message string }

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

func refuse(code, msg string) error { return &Refusal{code, msg} }

// Refusal codes.
const (
	CodeApprovalRequired = "approval_required"
	CodeNotOpen          = "not_open"
	CodeDraft            = "draft"
	CodeBaseNotDefault   = "base_not_default"
	CodeStaleHead        = "stale_head"
	CodeChecksFailed     = "checks_failed"
	CodeChecksPending    = "checks_pending"
	CodeNoChecks         = "no_checks"
	CodeMergeRefused     = "merge_refused"
	CodeUncertain        = "merge_uncertain"
	CodeUnavailable      = "github_unavailable"
)

// GitHub is the part of the GitHub App that merging uses.
type GitHub interface {
	PullRequest(ctx context.Context, repo github.Repo, number int) (*github.PullRequestInfo, error)
	MergePullRequest(ctx context.Context, repo github.Repo, number int, sha string) (*github.MergeResult, error)
}

// Project is what a merge needs to know of the owner's project.
type Project struct {
	ID, FullName, DefaultBranch string
	Policy                      dbstate.MergePolicy
}

// Service merges pull requests. Projects resolves the owner's project; nil reads the database.
type Service struct {
	Pool     *pgxpool.Pool
	GitHub   GitHub
	Checks   ci.Provider
	Projects func(ctx context.Context, ownerID, projectID, repository string) (Project, error)
	Log      *slog.Logger
}

// App is the GitHub App surface the service is built over.
type App interface {
	GitHub
	ci.GitHubAPI
}

// NewService builds the service over the GitHub App.
func NewService(pool *pgxpool.Pool, gh App, log *slog.Logger) *Service {
	return &Service{Pool: pool, GitHub: gh, Checks: ci.GitHub{API: gh}, Log: log}
}

// Input names one pull request. The main thread names the project by Repository ("owner/name")
// instead of ProjectID, and may leave ExpectedSHA empty to take the head as read.
type Input struct {
	OwnerID, ProjectID, Repository string
	PRNumber                       int
	ExpectedSHA                    string
}

// Result is where a pull request stands. CI is the verdict on HeadSHA; it is empty for a pull
// request that is no longer open.
type Result struct {
	ProjectID  string
	Repository string
	PRNumber   int
	Policy     dbstate.MergePolicy
	State      string // open, closed or merged
	Draft      bool
	HeadSHA    string
	CI         ci.State
	MergeSHA   string
	URL        string
}

func (s *Service) project(ctx context.Context, in Input) (Project, error) {
	if s.Projects != nil {
		return s.Projects(ctx, in.OwnerID, in.ProjectID, in.Repository)
	}
	q := dbq.New(s.Pool)
	var p Project
	if in.Repository != "" {
		row, err := q.GetProjectByFullName(ctx, dbq.GetProjectByFullNameParams{UserID: in.OwnerID, Lower: in.Repository})
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, ErrNotFound
		}
		if err != nil {
			return Project{}, err
		}
		p = Project{ID: row.ID, FullName: row.FullName, DefaultBranch: row.DefaultBranch, Policy: row.MergePolicy}
	} else {
		row, err := q.GetProjectAuthority(ctx, dbq.GetProjectAuthorityParams{ID: in.ProjectID, UserID: in.OwnerID})
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, ErrNotFound
		}
		if err != nil {
			return Project{}, err
		}
		p = Project{ID: row.ID, FullName: row.FullName, DefaultBranch: row.DefaultBranch, Policy: row.MergePolicy}
	}
	return p, nil
}

func repoOf(fullName string) (github.Repo, error) {
	owner, name, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || name == "" {
		return github.Repo{}, refuse("repository_mismatch", "the project has no usable repository name")
	}
	return github.Repo{Owner: owner, Name: name}, nil
}

func unavailable(err error) error {
	text := "unreachable"
	if st, ok := github.StatusOf(err); ok {
		text = fmt.Sprintf("status %d", st)
	}
	return refuse(CodeUnavailable, "GitHub could not be read: "+text)
}

// read resolves the project and reads the pull request.
func (s *Service) read(ctx context.Context, in Input) (Project, github.Repo, *github.PullRequestInfo, Result, error) {
	p, err := s.project(ctx, in)
	if err != nil {
		return Project{}, github.Repo{}, nil, Result{}, err
	}
	repo, err := repoOf(p.FullName)
	if err != nil {
		return Project{}, github.Repo{}, nil, Result{}, err
	}
	pr, err := s.GitHub.PullRequest(ctx, repo, in.PRNumber)
	switch {
	case errors.Is(err, github.ErrNotFound):
		return Project{}, github.Repo{}, nil, Result{}, ErrNotFound
	case err != nil:
		return Project{}, github.Repo{}, nil, Result{}, unavailable(err)
	}
	return p, repo, pr, resultOf(p, in.PRNumber, pr), nil
}

func resultOf(p Project, number int, pr *github.PullRequestInfo) Result {
	r := Result{
		ProjectID: p.ID, Repository: p.FullName, PRNumber: number, Policy: p.Policy,
		State: pr.State, Draft: pr.Draft, HeadSHA: pr.Head.SHA, URL: pr.HTMLURL,
	}
	if pr.Merged {
		r.State, r.MergeSHA = "merged", pr.MergeCommitSHA
	}
	return r
}

// judge reads the checks of the exact commit.
func (s *Service) judge(ctx context.Context, repo github.Repo, sha string) (ci.State, error) {
	checks, err := s.Checks.Checks(ctx, ci.Repo{Owner: repo.Owner, Name: repo.Name}, sha)
	if err != nil {
		return "", refuse(CodeUnavailable, "CI could not be read: "+err.Error())
	}
	state, _ := ci.Judge(checks)
	return state, nil
}

// Status reads where a pull request stands, and the CI verdict on its head while it is open.
func (s *Service) Status(ctx context.Context, in Input) (Result, error) {
	_, repo, _, r, err := s.read(ctx, in)
	if err != nil || r.State != "open" {
		return r, err
	}
	r.CI, err = s.judge(ctx, repo, r.HeadSHA)
	return r, err
}

// Merge merges the pull request when its head is the expected commit and that commit is green.
// approved is true only for merge_pull_request_with_approval, which kagent gates with the owner's
// approval card; without it a project under the approval policy refuses. A pull request that is
// already merged answers merged.
func (s *Service) Merge(ctx context.Context, in Input, approved bool) (Result, error) {
	p, repo, pr, r, err := s.read(ctx, in)
	if err != nil {
		return r, err
	}
	if p.Policy == dbstate.MergeApproval && !approved {
		return r, refuse(CodeApprovalRequired, "this project merges with the owner's approval: call merge_pull_request_with_approval")
	}
	switch {
	case r.State == "merged":
		return r, nil
	case r.State != "open":
		return r, refuse(CodeNotOpen, "the pull request is "+r.State)
	case r.Draft:
		return r, refuse(CodeDraft, "the pull request is a draft")
	case pr.Base.Ref != p.DefaultBranch:
		return r, refuse(CodeBaseNotDefault, "the pull request does not target "+p.DefaultBranch)
	case in.ExpectedSHA != "" && r.HeadSHA != in.ExpectedSHA:
		return r, refuse(CodeStaleHead, "the pull request's head is "+r.HeadSHA+", not the expected commit")
	}
	if r.CI, err = s.judge(ctx, repo, r.HeadSHA); err != nil {
		return r, err
	}
	switch r.CI {
	case ci.Green:
	case ci.Red:
		return r, refuse(CodeChecksFailed, "a check failed on "+r.HeadSHA+"; read check_status")
	case ci.Running:
		return r, refuse(CodeChecksPending, "checks are still running on "+r.HeadSHA+"; use watch_checks")
	default:
		return r, refuse(CodeNoChecks, "no checks ran on "+r.HeadSHA)
	}

	// An empty transaction re-checks the caller's credential (the MCP server's guard) right before
	// the write; nothing is held across the call to GitHub.
	if err := db.InTx(ctx, s.Pool, func(pgx.Tx) error { return nil }); err != nil {
		return r, err
	}
	res, mergeErr := s.GitHub.MergePullRequest(ctx, repo, in.PRNumber, r.HeadSHA)
	if mergeErr == nil && res != nil && res.Merged && res.SHA != "" {
		r.State, r.MergeSHA = "merged", res.SHA
		return r, nil
	}
	// The answer did not say merged: read the pull request rather than sending the merge again.
	after, err := s.GitHub.PullRequest(ctx, repo, in.PRNumber)
	if err == nil && after.Merged {
		return resultOf(p, in.PRNumber, after), nil
	}
	if st, ok := github.StatusOf(mergeErr); ok && st >= 400 && st < 500 && st != 429 {
		if st == 409 {
			return r, refuse(CodeStaleHead, "GitHub refused the merge: the head moved")
		}
		return r, refuse(CodeMergeRefused, fmt.Sprintf("GitHub refused the merge (status %d)", st))
	}
	s.log().WarnContext(ctx, "merge outcome unknown", "repository", p.FullName, "pr", in.PRNumber, "error", mergeErr)
	return r, refuse(CodeUncertain, "GitHub did not confirm the merge; read get_pull_request_merge_status before trying again")
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
