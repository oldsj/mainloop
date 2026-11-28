// Package privilegedtest is an in-memory GitHub for privileged-action tests.
package privilegedtest

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/privileged"
)

// GitHub holds pull requests by "owner/name#number" and records every write.
type GitHub struct {
	mu       sync.Mutex
	PRs      map[string]*github.PullRequestInfo
	Runs     []github.CheckRun
	Statuses []github.CommitStatus
	// MergeErr and CloseErr, when set, are returned once by the next write, after it applied when
	// Applied is set (a lost answer).
	MergeErr, CloseErr error
	Applied            bool
	Merges, Closes     []string
	Comments           []string
}

// New returns an empty GitHub.
func New() *GitHub { return &GitHub{PRs: map[string]*github.PullRequestInfo{}} }

func key(repo github.Repo, n int) string { return fmt.Sprintf("%s#%d", repo.FullName(), n) }

// Add stores an open pull request with the given head.
func (g *GitHub) Add(repo string, n int, head string) *github.PullRequestInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	yes := true
	p := &github.PullRequestInfo{
		Number: n, State: "open", Title: fmt.Sprintf("Change %d", n), Author: "octo-dev", Mergeable: &yes, MergeableState: "clean",
		HTMLURL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, n), Head: github.PRRef{Ref: fmt.Sprintf("feature-%d", n), SHA: head},
		Base: github.PRRef{Ref: "main"}, ChangedFiles: 2, Additions: 10, Deletions: 3,
	}
	g.PRs[fmt.Sprintf("%s#%d", repo, n)] = p
	return p
}

// Set changes a stored pull request under the lock.
func (g *GitHub) Set(repo string, n int, f func(*github.PullRequestInfo)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g.PRs[fmt.Sprintf("%s#%d", repo, n)])
}

func (g *GitHub) PullRequest(_ context.Context, repo github.Repo, n int) (*github.PullRequestInfo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.PRs[key(repo, n)]
	if !ok {
		return nil, github.ErrNotFound
	}
	c := *p
	return &c, nil
}

func (g *GitHub) CheckRuns(context.Context, github.Repo, string) ([]github.CheckRun, error) {
	return g.Runs, nil
}

func (g *GitHub) CommitStatuses(context.Context, github.Repo, string) ([]github.CommitStatus, error) {
	return g.Statuses, nil
}

func (g *GitHub) MergePullRequest(_ context.Context, repo github.Repo, n int, sha string) (*github.MergeResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.PRs[key(repo, n)]
	if !ok {
		return nil, github.ErrNotFound
	}
	if err := g.MergeErr; err != nil && !g.Applied {
		g.MergeErr = nil
		return nil, err
	}
	if p.Head.SHA != sha {
		return nil, &github.StatusError{Status: 409}
	}
	p.Merged, p.State, p.MergeCommitSHA = true, "closed", "f00dfeedf00dfeedf00dfeedf00dfeedf00dfeed"
	g.Merges = append(g.Merges, key(repo, n))
	if err := g.MergeErr; err != nil {
		g.MergeErr = nil
		return nil, err
	}
	return &github.MergeResult{Merged: true, SHA: p.MergeCommitSHA}, nil
}

func (g *GitHub) ClosePullRequest(_ context.Context, repo github.Repo, n int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.PRs[key(repo, n)]
	if !ok {
		return github.ErrNotFound
	}
	if err := g.CloseErr; err != nil && !g.Applied {
		g.CloseErr = nil
		return err
	}
	p.State = "closed"
	g.Closes = append(g.Closes, key(repo, n))
	if err := g.CloseErr; err != nil {
		g.CloseErr = nil
		return err
	}
	return nil
}

func (g *GitHub) CommentIssue(_ context.Context, repo github.Repo, n int, body string) (*github.IssueWrite, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Comments = append(g.Comments, key(repo, n)+": "+body)
	return &github.IssueWrite{Number: n, HTMLURL: fmt.Sprintf("https://github.com/%s/pull/%d#c", repo.FullName(), n)}, nil
}

// OnePassword is an in-memory privileged.OnePassword: one vault of items, each field addressed by
// id or title.
type OnePassword struct {
	mu    sync.Mutex
	items map[string]*opItem // by item title
	// ValueErr, when set, fails the next Value calls.
	ValueErr error
	Reads    int
}

type opItem struct {
	meta  privileged.OPItem
	value string
}

// NewOnePassword returns an empty fake.
func NewOnePassword() *OnePassword { return &OnePassword{items: map[string]*opItem{}} }

// Put adds or replaces an item with one field, bumping its version.
func (o *OnePassword) Put(vault, item, field, value string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	version := uint32(1)
	if old, ok := o.items[item]; ok {
		version = old.meta.Version + 1
	}
	o.items[item] = &opItem{value: value, meta: privileged.OPItem{
		VaultID: "vault-" + vault, VaultTitle: vault, ItemID: "item-" + item, ItemTitle: item, Category: "Password",
		Version: version, UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), FieldID: "field-" + field,
		FieldTitle: field, FieldType: "Concealed",
	}}
}

// Lookup implements privileged.OnePassword.
func (o *OnePassword) Lookup(_ context.Context, ref privileged.OPRef) (privileged.OPItem, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, it := range o.items {
		m := it.meta
		if (ref.Vault == m.VaultTitle || ref.Vault == m.VaultID) && (ref.Item == m.ItemTitle || ref.Item == m.ItemID) {
			if ref.Field != m.FieldTitle && ref.Field != m.FieldID {
				return privileged.OPItem{}, fmt.Errorf("%w: item %q has no field %q", privileged.ErrBadTarget, m.ItemTitle, ref.Field)
			}
			m.Empty = it.value == ""
			return m, nil
		}
	}
	return privileged.OPItem{}, fmt.Errorf("%w: vault %q has no item %q", privileged.ErrBadTarget, ref.Vault, ref.Item)
}

// Value implements privileged.OnePassword.
func (o *OnePassword) Value(_ context.Context, want privileged.OPItem) (privileged.OPItem, []byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Reads++
	if o.ValueErr != nil {
		return privileged.OPItem{}, nil, o.ValueErr
	}
	for _, it := range o.items {
		if it.meta.ItemID == want.ItemID && it.meta.FieldID == want.FieldID {
			return it.meta, []byte(it.value), nil
		}
	}
	return privileged.OPItem{}, nil, fmt.Errorf("%w: gone", privileged.ErrBadTarget)
}

// OPWriter is an in-memory privileged.OnePasswordWriter: one vault, kubernetes. It keeps every
// value it was given, so tests can check that none of them leaks.
type OPWriter struct {
	mu    sync.Mutex
	items map[string]*writtenItem // by item id
	seq   int
	// Values is every concealed value written, in order.
	Values []string
	// CreateErr fails the next Create (once) after the item was made, as a lost answer does; with
	// CreateLost the item is made, otherwise it is not.
	CreateErr  error
	CreateLost bool
	Creates    int
	Updates    int
}

type writtenItem struct {
	info    privileged.OPItemInfo
	values  map[string]string
	conceal map[string]bool
}

// NewOPWriter returns an empty vault.
func NewOPWriter() *OPWriter { return &OPWriter{items: map[string]*writtenItem{}} }

// Seed adds an item with the given public and concealed fields.
func (o *OPWriter) Seed(title, category string, public, concealed map[string]string) privileged.OPItemInfo {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.add(title, category, nil, public, concealed)
}

func (o *OPWriter) add(title, category string, tags []string, public, concealed map[string]string) privileged.OPItemInfo {
	o.seq++
	it := &writtenItem{values: map[string]string{}, conceal: map[string]bool{}}
	it.info = privileged.OPItemInfo{
		VaultID: "vault-kubernetes", VaultTitle: "kubernetes", ItemID: fmt.Sprintf("item-%d", o.seq), ItemTitle: title,
		Category: category, Version: 1, UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Tags: tags,
	}
	for l, v := range public {
		it.values[l] = v
	}
	for l, v := range concealed {
		it.values[l], it.conceal[l] = v, true
	}
	o.items[it.info.ItemID] = it
	return it.view()
}

func (w *writtenItem) view() privileged.OPItemInfo {
	out := w.info
	out.Fields, out.Public = nil, map[string]string{}
	labels := make([]string, 0, len(w.values))
	for l := range w.values {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for _, l := range labels {
		t := "Text"
		if w.conceal[l] {
			t = "Concealed"
		} else {
			out.Public[l] = w.values[l]
		}
		out.Fields = append(out.Fields, privileged.OPFieldInfo{Title: l, Type: t})
	}
	return out
}

// Edit changes an item behind the executor's back: it bumps the version.
func (o *OPWriter) Edit(title, label, value string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, it := range o.items {
		if it.info.ItemTitle == title {
			it.values[label] = value
			it.info.Version++
		}
	}
}

// Value is a field's value, for tests that check what was written.
func (o *OPWriter) Value(title, label string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, it := range o.items {
		if it.info.ItemTitle == title {
			v, ok := it.values[label]
			return v, ok
		}
	}
	return "", false
}

// Concealed says whether a field is stored concealed.
func (o *OPWriter) Concealed(title, label string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, it := range o.items {
		if it.info.ItemTitle == title {
			return it.conceal[label]
		}
	}
	return false
}

// Count is the number of items.
func (o *OPWriter) Count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.items)
}

// Vault implements privileged.OnePasswordWriter.
func (o *OPWriter) Vault(_ context.Context, vault string) (string, string, error) {
	if vault != "kubernetes" && vault != "vault-kubernetes" {
		return "", "", fmt.Errorf("%w: no vault %q", privileged.ErrBadTarget, vault)
	}
	return "vault-kubernetes", "kubernetes", nil
}

// Find implements privileged.OnePasswordWriter.
func (o *OPWriter) Find(_ context.Context, _, item string) (privileged.OPItemInfo, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var found []*writtenItem
	for _, it := range o.items {
		if it.info.ItemID == item || it.info.ItemTitle == item {
			found = append(found, it)
		}
	}
	switch len(found) {
	case 0:
		return privileged.OPItemInfo{VaultID: "vault-kubernetes", VaultTitle: "kubernetes"}, false, nil
	case 1:
		return found[0].view(), true, nil
	}
	return privileged.OPItemInfo{}, false, fmt.Errorf("%w: %d items are named %q", privileged.ErrBadTarget, len(found), item)
}

// Create implements privileged.OnePasswordWriter.
func (o *OPWriter) Create(_ context.Context, _, title, category, _, tag string, fields []privileged.OPFieldValue) (privileged.OPItemInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Creates++
	public, concealed := map[string]string{}, map[string]string{}
	for _, f := range fields {
		if f.Concealed {
			o.Values = append(o.Values, string(f.Value))
			concealed[f.Label] = string(f.Value)
		} else {
			public[f.Label] = string(f.Value)
		}
	}
	if err := o.CreateErr; err != nil && !o.CreateLost {
		o.CreateErr = nil
		return privileged.OPItemInfo{}, err
	}
	info := o.add(title, category, []string{tag}, public, concealed)
	if err := o.CreateErr; err != nil {
		o.CreateErr = nil
		return privileged.OPItemInfo{}, err
	}
	return info, nil
}

// Update implements privileged.OnePasswordWriter.
func (o *OPWriter) Update(_ context.Context, want privileged.OPItemInfo, tag string, change privileged.OPChange) (privileged.OPItemInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Updates++
	it, ok := o.items[want.ItemID]
	if !ok {
		return privileged.OPItemInfo{}, fmt.Errorf("%w: gone", privileged.ErrBadTarget)
	}
	if it.info.Version != want.Version {
		return privileged.OPItemInfo{}, privileged.ErrTargetChanged
	}
	for _, l := range change.Remove {
		delete(it.values, l)
		delete(it.conceal, l)
	}
	for _, f := range change.Set {
		if f.Concealed {
			o.Values = append(o.Values, string(f.Value))
		}
		it.values[f.Label], it.conceal[f.Label] = string(f.Value), f.Concealed
	}
	it.info.Tags = append(it.info.Tags, tag)
	it.info.Version++
	return it.view(), nil
}

// Consumers is a fixed answer for privileged.OPConsumers.
type Consumers struct {
	Names []string
	Err   error
}

// Consumers implements privileged.OPConsumers.
func (c Consumers) Consumers(context.Context, privileged.OPItemInfo) ([]string, error) {
	return c.Names, c.Err
}
