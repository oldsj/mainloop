package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/dotfiles"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/ownermemory"
)

// newDotfilesExports reads agent dotfiles sources through the GitHub App: refs and commits
// both through gh. Each ready export of an owner's own source is checked against
// their owner memory, flagging the entries its AGENTS.md already holds.
func newDotfilesExports(pool *pgxpool.Pool, gh *github.App, log *slog.Logger) *dotfiles.Exports {
	return &dotfiles.Exports{
		Pool: pool, Refs: gh, Seeder: gh, Log: log,
		OwnerExported: func(ctx context.Context, owner, commit string, agentsMD []byte) error {
			return ownermemory.CheckDotfiles(ctx, pool, owner, commit, agentsMD)
		},
	}
}
