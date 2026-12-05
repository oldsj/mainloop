// Package gittoken keeps agent Git's GitHub App installation token fresh in one Kubernetes Secret.
// infra's EgressPolicy injects that Secret on https://github.com and api.github.com, so agents
// clone, branch and push straight to GitHub; Mainloop proxies none of it (docs/specs/agent-git.md).
//
// The token covers the owner's projects. It can push only while every one of them has a ruleset
// guarding its default branch (projects.default_branch_guarded); otherwise it is read-only, since
// one token carries one set of permissions and the ruleset is the only thing that keeps an agent's
// push off a default branch.
//
// The write is an idempotent overwrite of a value that expires on its own, so it has no intent row:
// a lost write is repeated by the next sweep, and a restart mints again at once.
package gittoken

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/reconcile"
)

// The token's permissions: a guarded set of projects may push, and workflows:write lets an agent
// change CI files, which GitHub otherwise refuses on push. Unguarded, agents can only read.
var (
	WritePermissions = github.Permissions{"contents": github.Write, "workflows": github.Write}
	ReadPermissions  = github.Permissions{"contents": github.Read}
)

const (
	// RefreshEvery is how often a token is replaced. GitHub's last an hour, so an agent that read the
	// Secret just before a refresh still has half an hour.
	RefreshEvery = 30 * time.Minute
	// expiryMargin is how long before its expiry a token is replaced, whatever RefreshEvery says.
	expiryMargin = 10 * time.Minute
	sweepEvery   = time.Minute
)

// Minter mints the token. [*github.App] implements it.
type Minter interface {
	MintAgentToken(ctx context.Context, repos []github.Repo, perms github.Permissions) (github.AgentToken, error)
}

// Store writes the token into the one Secret. [*SecretStore] implements it.
type Store interface {
	Write(ctx context.Context, token string) error
}

// Plan is what one token covers: one owner's repositories and the permissions they allow.
type Plan struct {
	Repos []github.Repo
	Perms github.Permissions
	// Write is true when every covered project's default branch is guarded.
	Write bool
	// Left are the projects of other GitHub owners: one token is one installation, so they are not
	// covered.
	Left []string
}

// PlanFor chooses the token's scope from the owner's projects. It covers the GitHub owner with the
// most projects (the alphabetically first on a tie). It may push only if every one of those
// projects is known to be guarded; a project whose rules were never read counts as unguarded.
func PlanFor(rows []dbq.ListAgentGitProjectsRow) Plan {
	count := map[string]int{}
	for _, r := range rows {
		count[strings.ToLower(r.Owner)]++
	}
	owner := ""
	for o, n := range count {
		if owner == "" || n > count[owner] || (n == count[owner] && o < owner) {
			owner = o
		}
	}
	p := Plan{Write: owner != ""}
	for _, r := range rows {
		if strings.ToLower(r.Owner) != owner {
			p.Left = append(p.Left, r.Owner+"/"+r.Name)
			continue
		}
		p.Repos = append(p.Repos, github.Repo{Owner: r.Owner, Name: r.Name})
		p.Write = p.Write && r.DefaultBranchGuarded != nil && *r.DefaultBranchGuarded
	}
	slices.SortFunc(p.Repos, func(a, b github.Repo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	p.Perms = ReadPermissions
	if p.Write {
		p.Perms = WritePermissions
	}
	return p
}

func (p Plan) key() string {
	names := make([]string, 0, len(p.Repos))
	for _, r := range p.Repos {
		names = append(names, strings.ToLower(r.FullName()))
	}
	return fmt.Sprintf("%v|%s", p.Write, strings.Join(names, ","))
}

// Refresher is the sweep that keeps the Secret's token fresh.
type Refresher struct {
	Pool    *pgxpool.Pool
	OwnerID string
	Minter  Minter
	Store   Store
	Log     *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu   sync.Mutex
	last string    // the plan of the token last written
	next time.Time // when that token is due for replacement
}

// Sweep runs Refresh every minute. It mints only when the token is due or its scope changed.
func (r *Refresher) Sweep() reconcile.Sweep {
	return reconcile.Sweep{Name: "agent-git-token", Every: sweepEvery, Run: r.Refresh}
}

// Refresh mints and writes a new token when the last one written is due for replacement, or when
// the projects it should cover, or whether they may push, changed. With no project there is
// nothing to cover and the Secret is left as it is.
func (r *Refresher) Refresh(ctx context.Context) error {
	rows, err := dbq.New(r.Pool).ListAgentGitProjects(ctx, r.OwnerID)
	if err != nil {
		return fmt.Errorf("gittoken: list projects: %w", err)
	}
	plan := PlanFor(rows)
	if len(plan.Repos) == 0 {
		return nil
	}
	now := r.now()
	r.mu.Lock()
	due := plan.key() != r.last || !now.Before(r.next)
	r.mu.Unlock()
	if !due {
		return nil
	}
	tok, err := r.Minter.MintAgentToken(ctx, plan.Repos, plan.Perms)
	if err != nil {
		return fmt.Errorf("gittoken: mint: %w", err)
	}
	if err := r.Store.Write(ctx, tok.Value); err != nil {
		return err
	}
	next := now.Add(RefreshEvery)
	if soon := tok.ExpiresAt.Add(-expiryMargin); soon.Before(next) {
		next = soon
	}
	r.mu.Lock()
	r.last, r.next = plan.key(), next
	r.mu.Unlock()
	r.log().InfoContext(ctx, "agent git token refreshed", "repositories", len(plan.Repos), "write", plan.Write,
		"expires_at", tok.ExpiresAt, "not_covered", plan.Left)
	return nil
}

func (r *Refresher) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Refresher) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// ErrSecretMissing means the Secret does not exist. Mainloop may only get and update it, by name:
// the infrastructure repository creates it, next to the EgressPolicy that injects it.
var ErrSecretMissing = errors.New("gittoken: the agent Git token Secret does not exist")

// SecretStore writes the token into one key of one existing Secret. Its Role grants get, update
// and patch on that one name and nothing else (charts/mainloop/templates/git-token.yaml).
type SecretStore struct {
	Client    kubernetes.Interface
	Namespace string
	Name      string
	// Key gets the raw token (Bearer, for api.github.com); BasicKey gets
	// base64("x-access-token:<token>") (Basic, for Git on github.com).
	Key      string
	BasicKey string
}

// NewInCluster builds the store from the pod's service account and the configured Secret.
func NewInCluster(cfg config.GitToken) (*SecretStore, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("gittoken: in-cluster config: %w", err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("gittoken: build client: %w", err)
	}
	return &SecretStore{Client: client, Namespace: cfg.Namespace, Name: cfg.SecretName, Key: cfg.Key, BasicKey: cfg.BasicKey}, nil
}

// Write sets both forms of the token on the Secret in one update, keeping its other keys, labels
// and annotations. The update carries the read's resourceVersion, so a concurrent writer makes it
// fail and the next sweep writes again. Errors never include the token.
func (s *SecretStore) Write(ctx context.Context, token string) error {
	secrets := s.Client.CoreV1().Secrets(s.Namespace)
	cur, err := secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %s/%s", ErrSecretMissing, s.Namespace, s.Name)
	}
	if err != nil {
		return fmt.Errorf("gittoken: read %s/%s: %w", s.Namespace, s.Name, err)
	}
	next := cur.DeepCopy()
	if next.Data == nil {
		next.Data = map[string][]byte{}
	}
	next.Data[s.Key] = []byte(token)
	if s.BasicKey != "" {
		next.Data[s.BasicKey] = []byte(BasicCredential(token))
	}
	if _, err := secrets.Update(ctx, next, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("gittoken: write %s/%s: %w", s.Namespace, s.Name, err)
	}
	return nil
}

// BasicCredential is the Basic credential GitHub accepts for an App installation token over Git
// smart HTTP: base64("x-access-token:<token>"), without the "Basic " prefix the gateway adds.
func BasicCredential(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
}
