package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/db/dbstate"
	"github.com/oldsj/mainloop/server/internal/events"
)

// A code task waiting on publication whose pull request was closed without merging can never
// complete by itself. Who decides what happens is not always the owner (docs/specs/tasks.md):
//
//   - a replacement pull request in the task's own tree, or a closed pull request that says it was
//     superseded, completes the task, linked to the replacement;
//   - otherwise the task's delegating supervisor is told, in a delivery with its children's
//     reports, and decides: cancel, follow up for a new pull request, or escalate in a report of
//     its own;
//   - a task with nobody above it to ask (or whose supervisor has ended) is the owner's, and the
//     attention sweep opens the item.
//
// One task_pr_closures row per task and pull request number holds the outcome, so the decision is
// made once and a sweep that runs again changes nothing.

const (
	closureSupervisor = dbstate.ClosureSupervisor
	closureOwner      = dbstate.ClosureOwner
	closureSuperseded = dbstate.ClosureSuperseded
)

// closureBatch is how many closed-pull-request tasks one sweep looks at.
const closureBatch = 50

// supersededByText finds "superseded by #10", "replaced by owner/repo#10", "in favour of <pull
// request URL>" and the like in the text of a closed pull request.
var supersededByText = regexp.MustCompile(`(?i)\b(?:(?:superseded|replaced|obsoleted)\s+by|in\s+favou?r\s+of)\s+` +
	`(?:(?:pr|pull\s+request)\s+)?(?:https?://github\.com/([\w.-]+/[\w.-]+)/pull/|([\w.-]+/[\w.-]+)#|#)(\d+)\b`)

// supersededBy is the pull request the text of a closed pull request #own in repo names as its
// replacement, or zero. A reference into another repository is not one.
func supersededBy(text, repo string, own int) int {
	for _, m := range supersededByText.FindAllStringSubmatch(text, -1) {
		other := m[1]
		if other == "" {
			other = m[2]
		}
		if other != "" && !strings.EqualFold(other, repo) {
			continue
		}
		if n, err := strconv.Atoi(m[3]); err == nil && n > 0 && n != own {
			return n
		}
	}
	return 0
}

func prNumber(n *int32) int {
	if n == nil {
		return 0
	}
	return int(*n)
}

// mentions reports whether text refers to pull request n, as #n or as a /pull/n link.
func mentions(text string, n int) bool {
	re := regexp.MustCompile(fmt.Sprintf(`(?:#|/pull/)%d(?:[^0-9A-Za-z_]|$)`, n))
	return re.MatchString(text)
}

// replacement finds the pull request that replaced the closed one of task t: the one its own body
// names, or the first newer pull request, open or merged, of another task in the same tree and
// repository whose body refers to the closed one. The text is the agents' own, untrusted, and only
// decides that the task is not the owner's to settle. It returns the number and its link, or zero.
func (s *Service) replacement(ctx context.Context, q *dbq.Queries, t dbq.Task) (int, string, error) {
	own := prNumber(t.PrNumber)
	repo := deref(t.PrRepository)
	if own <= 0 || repo == "" {
		return 0, "", nil
	}
	if d := storedDescription(t.PrDescription); d != nil && d.PrNumber == own {
		if n := supersededBy(d.Excerpt, repo, own); n > 0 {
			return n, pullLink(deref(t.PrUrl), repo, own, n), nil
		}
	}
	rows, err := q.ListReplacementCandidates(ctx, dbq.ListReplacementCandidatesParams{
		RootTaskID: t.RootTaskID, ID: t.ID, OwnerID: t.OwnerID, PrRepository: &repo, PrNumber: t.PrNumber,
	})
	if err != nil {
		return 0, "", err
	}
	for _, r := range rows {
		n := prNumber(r.PrNumber)
		if d := storedDescription(r.PrDescription); d != nil && d.PrNumber == n && mentions(d.Excerpt, own) {
			return n, pullLink(deref(r.PrUrl), repo, n, n), nil
		}
	}
	return 0, "", nil
}

// pullLink is the link of pull request n, derived from the link of pull request from when there is
// one.
func pullLink(url, repo string, from, n int) string {
	if base, ok := strings.CutSuffix(url, "/pull/"+strconv.Itoa(from)); ok {
		return base + "/pull/" + strconv.Itoa(n)
	}
	return "https://github.com/" + repo + "/pull/" + strconv.Itoa(n)
}

// settleClosed decides one task whose pull request was closed without merging: see the comment at
// the top of this file. The state is re-read under the task's lock, so a concurrent report, cancel,
// retry or new projection is seen.
func (s *Service) settleClosed(ctx context.Context, id string) error {
	return s.tx(ctx, func(q *dbq.Queries) ([]events.Draft, error) {
		t, err := q.GetTaskByIDForUpdate(ctx, id)
		if err != nil {
			return nil, err
		}
		if t.Status != dbstate.TaskWaiting || t.Reason == nil || *t.Reason != dbstate.ReasonPublication ||
			t.PrState != prClosed || t.PrNumber == nil {
			return nil, nil
		}
		closure, err := q.GetPRClosure(ctx, dbq.GetPRClosureParams{TaskID: t.ID, PrNumber: *t.PrNumber})
		known := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		by, link, err := s.replacement(ctx, q, t)
		if err != nil {
			return nil, err
		}
		if by > 0 && t.CurrentAttemptID != nil {
			if busy, err := sessionBusy(ctx, q, t); err != nil || busy {
				return nil, err
			}
			return s.completeSuperseded(ctx, q, t, closure, known, by, link)
		}
		parentLive, err := s.parentLive(ctx, q, t, closure.ID)
		if err != nil {
			return nil, err
		}
		switch {
		case !known:
			state := closureOwner
			if parentLive {
				state = closureSupervisor
			}
			closure, err = q.InsertPRClosure(ctx, dbq.InsertPRClosureParams{
				ID: uuid.NewString(), OwnerID: t.OwnerID, TaskID: t.ID, PrNumber: *t.PrNumber, State: state,
			})
			if err != nil || state == closureOwner {
				return nil, err
			}
			did := uuid.NewString()
			if err := q.InsertPRClosureDelivery(ctx, dbq.InsertPRClosureDeliveryParams{
				ID: did, PrClosureID: &closure.ID, RecipientKey: "parent-task:" + deref(t.ParentTaskID),
			}); err != nil {
				return nil, err
			}
			return nil, s.notify(ctx, q, EventChannel, did)
		case closure.State == closureSupervisor && !parentLive:
			// Nobody above the task is left to decide: it is the owner's.
			_, err = q.SetPRClosureState(ctx, dbq.SetPRClosureStateParams{ID: closure.ID, State: closureOwner})
			return nil, err
		}
		return nil, nil
	})
}

// parentLive reports whether the task has a delegating parent that has not ended, and whose notice
// (closure id, when there is one) has not been given up on: someone above the task who can decide.
// A task with no parent (main's own delegation) has none, and its pull request is the owner's to
// settle.
func (s *Service) parentLive(ctx context.Context, q *dbq.Queries, t dbq.Task, closureID string) (bool, error) {
	if t.ParentTaskID == nil {
		return false, nil
	}
	p, err := q.GetTaskByID(ctx, *t.ParentTaskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if TaskFinal(p.Status) {
		return false, nil
	}
	if closureID == "" {
		return true, nil
	}
	cancelled, err := q.PRClosureDeliveryCancelled(ctx, &closureID)
	return !cancelled, err
}

// completeSuperseded completes a task whose closed pull request was replaced by pull request by,
// and records why in a report on its current attempt (read on the task page and by its supervisor
// like any other). The task moves alone; the settle sweep then drains and stops its attempt.
func (s *Service) completeSuperseded(ctx context.Context, q *dbq.Queries, t dbq.Task, closure dbq.TaskPrClosure, known bool, by int, link string) ([]events.Draft, error) {
	if err := TransitionTask(TaskState{Status: t.Status, Reason: *t.Reason}, TaskState{Status: dbstate.TaskCompleted}); err != nil {
		return nil, err
	}
	n := int32(by) //nolint:gosec // a pull request number is small
	if known {
		if _, err := q.SetPRClosureState(ctx, dbq.SetPRClosureStateParams{ID: closure.ID, State: closureSuperseded, SupersededBy: &n}); err != nil {
			return nil, err
		}
	} else if _, err := q.InsertPRClosure(ctx, dbq.InsertPRClosureParams{
		ID: uuid.NewString(), OwnerID: t.OwnerID, TaskID: t.ID, PrNumber: *t.PrNumber, State: closureSuperseded, SupersededBy: &n,
	}); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Pull request #%d was closed without merging. It was superseded by #%d (%s), so this task "+
		"is complete and its work continues there. Mainloop completed it, not the task's agent.", *t.PrNumber, by, link)
	requestID := fmt.Sprintf("superseded:%d", *t.PrNumber)
	sum := sha256.Sum256([]byte(requestID + "\x00" + summary))
	reportID := uuid.NewString()
	if _, err := q.InsertTaskReport(ctx, dbq.InsertTaskReportParams{
		ID: reportID, TaskID: t.ID, AttemptID: deref(t.CurrentAttemptID), RequestID: requestID,
		RequestDigest: hex.EncodeToString(sum[:]), Summary: summary, Outcome: dbstate.OutcomeCompleted,
		EvidenceRefs: []string{link}, TaskVersion: t.Version + 1, ScreenshotIds: []string{},
	}); err != nil {
		return nil, err
	}
	after, err := q.UpdateTaskState(ctx, dbq.UpdateTaskStateParams{ID: t.ID, Version: t.Version, Status: dbstate.TaskCompleted})
	if err != nil {
		return nil, err
	}
	if err := s.deliverReport(ctx, q, t, reportID, dbstate.OutcomeCompleted); err != nil {
		return nil, err
	}
	return []events.Draft{s.updated(after)}, nil
}

// closureText is what a supervisor reads when the pull request of one of its children was closed
// without merging. It is the supervisor's to decide, and goes to the owner only if it escalates, so
// it says how, and what the owner should be told.
func closureText(t dbq.Task, c dbq.TaskPrClosure) string {
	link := ""
	if t.PrUrl != nil && t.PrNumber != nil && *t.PrNumber == c.PrNumber {
		link = " (" + *t.PrUrl + ")"
	}
	return fmt.Sprintf("[child task %s (%s): its pull request #%d was closed without merging%s]\n"+
		"The task is waiting on publication and cannot finish on its own. Mainloop found no replacement "+
		"pull request in your task tree, so it is yours to decide; it goes to the owner only if you escalate. "+
		"Read the closing comment and your other pull requests, then:\n"+
		"- replaced, or no longer wanted: cancel it with task_cancel;\n"+
		"- still needed: follow up the task so its agent opens a new pull request;\n"+
		"- only the owner can decide it: report blocked with an owner_action that says what happened and what "+
		"you recommend, in plain words, for example \"PR #%d was closed. I suggest: cancel, since it was replaced by #N.\"",
		t.ID, shortTitle(t.Title), c.PrNumber, link, c.PrNumber)
}
