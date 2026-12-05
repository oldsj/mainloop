package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/merge"
	"github.com/oldsj/mainloop/server/internal/prs"
)

// pullRequestTools are the pull-request and merge tools. Opening a pull request writes a durable
// intent row that a reconcile loop carries out, so a call that is cut off or repeated never sends a
// second pull request. A merge is one exact-head check and GitHub's own SHA-guarded merge; an
// unknown outcome is settled by reading the pull request (package merge). The services are nil in a
// process that has no GitHub App, and then the tools answer that they are unavailable.
func (s *Server) pullRequestTools() []Tool {
	id := stringSchema(1, 100)
	sha := map[string]any{"type": "string", "pattern": "^[0-9a-f]{40}$"}
	// The main thread names a pull request by number, in any of the owner's projects: by project_id
	// or by repository ("owner/name"), and expected_sha may be left out to take the head as read.
	// Every other session must give its own project_id and the exact expected_sha.
	prCall := objectSchema(map[string]any{
		"project_id":   id,
		"repository":   stringSchema(3, 200),
		"pr_number":    map[string]any{"type": "integer", "exclusiveMinimum": 0},
		"expected_sha": sha,
	}, "pr_number")
	statusCall := objectSchema(map[string]any{
		"project_id": id,
		"repository": stringSchema(3, 200),
		"pr_number":  map[string]any{"type": "integer", "exclusiveMinimum": 0},
	}, "pr_number")
	return []Tool{
		{
			Name: agentauth.ToolOpenPullRequest,
			Description: "Open a same-repository feature-branch PR against the current default branch. Supply a stable " +
				"request_id for retries; uncertain outcomes are reconciled without resending.",
			InputSchema: objectSchema(map[string]any{
				"project_id":   id,
				"branch":       stringSchema(1, 255),
				"expected_sha": sha,
				"title":        stringSchema(1, 256),
				"body":         stringSchema(0, 60000),
				"request_id":   id,
			}, "project_id", "branch", "expected_sha", "title", "body", "request_id"),
			Handle: s.openPullRequest,
		},
		{
			Name: agentauth.ToolMergePullRequest,
			Description: "Squash-merge a PR once every check on its exact head is green, under the project's auto merge policy. " +
				"Refuses a stale head (stale_head), a red or running head, and approval-policy projects (approval_required). " +
				"Workspace sessions give project_id and expected_sha; the main thread may give repository instead and omit expected_sha.",
			InputSchema: prCall, Handle: s.mergePullRequest,
		},
		{
			Name: agentauth.ToolMergePullRequestApproval,
			Description: "Squash-merge a PR after the owner approves this call, once every check on its exact head is green. " +
				"Use it when the project's merge policy is approval. Same arguments as merge_pull_request.",
			InputSchema: prCall, Handle: s.mergeApproved,
		},
		{
			Name:        agentauth.ToolGetPullRequestMergeStatus,
			Description: "Read a PR's merge state: the project's merge policy, the PR state and head, the CI verdict on that head, and the merge commit once merged.",
			InputSchema: statusCall, Handle: s.mergeStatus,
		},
	}
}

// projectAuthority fails closed: the actor must belong to the project it names. An agent without a
// project, or in another one, cannot open or merge there.
func projectAuthority(a agentauth.Actor, projectID string) error {
	if a.ProjectID == "" || a.ProjectID != projectID {
		return failure("forbidden", "this session has no authority over that project")
	}
	return nil
}

func (s *Server) openPullRequest(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	var in struct {
		ProjectID   string `json:"project_id"`
		Branch      string `json:"branch"`
		ExpectedSHA string `json:"expected_sha"`
		Title       string `json:"title"`
		Body        string `json:"body"`
		RequestID   string `json:"request_id"`
	}
	if err := decode(raw, &in); err != nil {
		return Result{}, err
	}
	var err error
	if in.ProjectID, err = text(in.ProjectID, 1, 100); err != nil {
		return Result{}, err
	}
	if in.Branch, err = text(in.Branch, 1, 255); err != nil {
		return Result{}, err
	}
	if in.Title, err = text(in.Title, 1, 256); err != nil {
		return Result{}, err
	}
	if in.RequestID, err = text(in.RequestID, 1, 100); err != nil {
		return Result{}, err
	}
	if !isSHA(in.ExpectedSHA) || len(in.Body) > 60000 {
		return Result{}, errValidation
	}
	if s.PRs == nil {
		return Result{}, failure("unavailable", "pull requests are not available")
	}
	if err := projectAuthority(a, in.ProjectID); err != nil {
		return Result{}, err
	}
	res, err := s.PRs.Open(ctx, prs.OpenInput{
		OwnerID: a.UserID, ProjectID: in.ProjectID, SessionID: a.BindingID,
		Branch: in.Branch, ExpectedSHA: in.ExpectedSHA, Title: in.Title, Body: in.Body, RequestID: in.RequestID,
	})
	if err != nil {
		return Result{}, prFailure(err)
	}
	m := map[string]any{
		"id": res.ID, "state": string(res.State), "repository": res.Repository, "head": res.Head, "base": res.Base,
	}
	line := fmt.Sprintf("pull request %s: %s", res.ID, res.State)
	if res.Number > 0 {
		m["pr_number"], m["url"] = res.Number, res.URL
		line += fmt.Sprintf(" #%d %s", res.Number, res.URL)
	}
	if res.Detail != "" {
		m["detail"] = res.Detail
		line += " (" + res.Detail + ")"
	}
	m["text"] = line
	return Result{Text: line, Structured: m}, nil
}

type prInput struct {
	ProjectID   string `json:"project_id"`
	Repository  string `json:"repository"`
	PRNumber    int    `json:"pr_number"`
	ExpectedSHA string `json:"expected_sha"`
}

// isMain is the owner's main thread, which may merge in any of the owner's projects.
func isMain(a agentauth.Actor) bool { return a.Role == dbstate.RoleMain && a.Depth == 0 }

// decodePR validates a merge or status call. withSHA is false for the status read, which takes no
// expected_sha.
func (s *Server) decodePR(a agentauth.Actor, raw json.RawMessage, withSHA bool) (merge.Input, error) {
	var in prInput
	if err := decode(raw, &in); err != nil {
		return merge.Input{}, err
	}
	main := isMain(a)
	switch {
	case in.PRNumber <= 0, in.ExpectedSHA != "" && !isSHA(in.ExpectedSHA),
		!withSHA && in.ExpectedSHA != "",
		withSHA && !main && in.ExpectedSHA == "",
		!main && in.Repository != "",
		(in.ProjectID == "") == (in.Repository == ""):
		return merge.Input{}, errValidation
	}
	if s.Merge == nil {
		return merge.Input{}, failure("unavailable", "merges are not available")
	}
	var err error
	if in.Repository == "" {
		if in.ProjectID, err = text(in.ProjectID, 1, 100); err != nil {
			return merge.Input{}, err
		}
	} else if in.Repository, err = text(in.Repository, 3, 200); err != nil {
		return merge.Input{}, err
	}
	if !main {
		if err := projectAuthority(a, in.ProjectID); err != nil {
			return merge.Input{}, err
		}
	}
	return merge.Input{
		OwnerID: a.UserID, ProjectID: in.ProjectID, Repository: in.Repository,
		PRNumber: in.PRNumber, ExpectedSHA: in.ExpectedSHA,
	}, nil
}

func (s *Server) mergePullRequest(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	in, err := s.decodePR(a, raw, true)
	if err != nil {
		return Result{}, err
	}
	return mergeResult(s.Merge.Merge(ctx, in, false))
}

// mergeApproved is served only on the approval surface, which kagent binds with requireApproval:
// the owner approved this exact call before it reached Mainloop.
func (s *Server) mergeApproved(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	in, err := s.decodePR(a, raw, true)
	if err != nil {
		return Result{}, err
	}
	return mergeResult(s.Merge.Merge(ctx, in, true))
}

func (s *Server) mergeStatus(ctx context.Context, a agentauth.Actor, raw json.RawMessage) (Result, error) {
	in, err := s.decodePR(a, raw, false)
	if err != nil {
		return Result{}, err
	}
	return mergeResult(s.Merge.Status(ctx, in))
}

func isSHA(v string) bool {
	if len(v) != 40 {
		return false
	}
	return strings.Trim(v, "0123456789abcdef") == ""
}

// mergeResult shows where a pull request stands to the agent, or why the merge was refused.
func mergeResult(r merge.Result, err error) (Result, error) {
	if err != nil {
		return Result{}, mergeFailure(err)
	}
	m := map[string]any{
		"project_id": r.ProjectID, "repository": r.Repository, "pr_number": r.PRNumber,
		"merge_policy": string(r.Policy), "state": r.State, "head_sha": r.HeadSHA,
	}
	line := fmt.Sprintf("%s#%d: %s at %s", r.Repository, r.PRNumber, r.State, r.HeadSHA)
	if r.Draft {
		m["draft"] = true
	}
	if r.CI != "" {
		m["ci_state"] = string(r.CI)
		line += ", checks " + string(r.CI)
	}
	if r.MergeSHA != "" {
		m["merge_sha"] = r.MergeSHA
		line += ", merge commit " + r.MergeSHA
	}
	if r.URL != "" {
		m["url"] = r.URL
	}
	line += " (merge policy " + string(r.Policy) + ")"
	m["text"] = line
	return Result{Text: line, Structured: m}, nil
}

func mergeFailure(err error) error {
	var r *merge.Refusal
	switch {
	case errors.As(err, &r):
		return failure(r.Code, r.Message)
	case errors.Is(err, merge.ErrNotFound):
		return failure("not_found", "no such project or pull request")
	}
	return err
}

func prFailure(err error) error {
	var r *prs.Refusal
	switch {
	case errors.As(err, &r):
		return failure(r.Code, r.Message)
	case errors.Is(err, prs.ErrNotFound):
		return failure("not_found", "no such project")
	case errors.Is(err, prs.ErrConflict):
		return failure("request_payload_conflict", "this request_id was used with other arguments")
	}
	return err
}
