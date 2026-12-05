package main

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/merge"
	"github.com/oldsj/mainloop/server/internal/prs"
)

// newPullRequestServices builds the pull-request and merge services over the GitHub App. The API
// process runs the pull-request loop; the MCP process's tools write its intent rows and merge
// directly. With no App they are nil, and the tools answer that they are unavailable.
func newPullRequestServices(pool *pgxpool.Pool, gh *github.App, log *slog.Logger) (*prs.Service, *merge.Service) {
	if gh == nil {
		return nil, nil
	}
	return prs.NewService(pool, gh, log), merge.NewService(pool, gh, log)
}

// newGitHubApp builds the GitHub App client, or nil when no App is configured.
func newGitHubApp(cfg *config.Config) (*github.App, error) {
	if cfg.GitHub.AppID == "" {
		return nil, nil
	}
	return github.NewApp(github.Options{AppID: cfg.GitHub.AppID, PrivateKey: cfg.GitHub.AppPrivateKey.Reveal()})
}
