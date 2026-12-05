package dbstate

// PRCreationState is pr_creations.state. Pending, dispatching and uncertain are the states a loop
// works on; created and refused are final.
type PRCreationState string

// Pull request creation states.
const (
	PRPending     PRCreationState = "pending"
	PRDispatching PRCreationState = "dispatching"
	PRUncertain   PRCreationState = "uncertain"
	PRCreated     PRCreationState = "created"
	PRRefused     PRCreationState = "refused"
)

// IssueWriteState is issue_writes.state. Pending, dispatching and uncertain are the states a loop
// works on; created and refused are final.
type IssueWriteState string

// Issue write states.
const (
	IssueWritePending     IssueWriteState = "pending"
	IssueWriteDispatching IssueWriteState = "dispatching"
	IssueWriteUncertain   IssueWriteState = "uncertain"
	IssueWriteCreated     IssueWriteState = "created"
	IssueWriteRefused     IssueWriteState = "refused"
)

// IssueWriteKind is issue_writes.kind.
type IssueWriteKind string

// Issue write kinds.
const (
	IssueWriteIssue   IssueWriteKind = "issue"
	IssueWriteComment IssueWriteKind = "comment"
	// IssueWritePRComment is a conversation comment on a pull request.
	IssueWritePRComment IssueWriteKind = "pr_comment"
	// IssueWritePRReview is a COMMENT review with inline comments on a pull request.
	IssueWritePRReview IssueWriteKind = "pr_review"
)
