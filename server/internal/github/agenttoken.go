package github

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	gh "github.com/google/go-github/v88/github"
)

// AgentToken is an installation token for agent Git, which infra's egress injects on github.com
// and api.github.com (docs/specs/agent-git.md). Unlike every other token here it leaves the App:
// the caller writes it into one Kubernetes Secret.
type AgentToken struct {
	Value     string
	ExpiresAt time.Time
}

// ErrAgentTokenScope means the repositories of an agent token are empty or not all one owner's.
var ErrAgentTokenScope = errors.New("github: an agent token covers one owner's repositories")

// MintAgentToken mints an installation token limited to repos, all of one owner and so of one
// installation, with exactly perms. The mint passes the allowlist like any other: it must name the
// installation found for the first repository and exactly these repositories and permissions.
func (a *App) MintAgentToken(ctx context.Context, repos []Repo, perms Permissions) (AgentToken, error) {
	if len(repos) == 0 {
		return AgentToken{}, ErrAgentTokenScope
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		if !strings.EqualFold(r.Owner, repos[0].Owner) {
			return AgentToken{}, ErrAgentTokenScope
		}
		names = append(names, r.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	fields, err := PermissionFields(perms)
	if err != nil {
		return AgentToken{}, err
	}
	allow := a.allowlist(Scope{Repo: repos[0], Permissions: perms, Repositories: names})
	id, err := a.installation(ctx, allow, repos[0])
	if err != nil {
		return AgentToken{}, err
	}
	allow.BindInstallation(id)
	atr := ghinstallation.NewAppsTransportFromPrivateKey(allow, a.id, a.key)
	atr.BaseURL = strings.TrimSuffix(a.base.String(), "/")
	client, err := a.newGitHub(atr)
	if err != nil {
		return AgentToken{}, err
	}
	tok, _, err := client.Apps.CreateInstallationToken(ctx, id, &gh.InstallationTokenOptions{Repositories: names, Permissions: fields})
	if err != nil {
		return AgentToken{}, a.opaque(err)
	}
	if tok.GetToken() == "" || tok.ExpiresAt == nil {
		return AgentToken{}, ErrInvalidToken
	}
	return AgentToken{Value: tok.GetToken(), ExpiresAt: tok.GetExpiresAt().Time}, nil
}
