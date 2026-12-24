package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/devloop"
	"github.com/oldsj/mainloop/server/internal/httpx"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/mcpserver"
	"github.com/oldsj/mainloop/server/internal/preview"
	"github.com/oldsj/mainloop/server/internal/providers"
	"github.com/oldsj/mainloop/server/internal/schedules"
	"github.com/oldsj/mainloop/server/internal/screenshot"
	"github.com/oldsj/mainloop/server/internal/sessions"
	"github.com/oldsj/mainloop/server/internal/tasks"
	"github.com/oldsj/mainloop/server/internal/topics"
	"github.com/oldsj/mainloop/server/internal/transcripts"
	"github.com/oldsj/mainloop/server/internal/webfetch"
)

// serveMCP runs the MCP listener. It reads the database and never touches Kubernetes; agents
// authenticate with the Actor JWT Substrate's egress gateway injects, checked against the issuer's
// key set.
func serveMCP(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	tokens, err := agentauth.NewActorJWT(cfg.MCPActorJWT.Issuer, cfg.MCPActorJWT.JWKSURL, cfg.MCPActorJWT.Audience, cfg.MCPActorJWT.CAFile)
	if err != nil {
		return err
	}
	pool, err := db.NewPool(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	reg, err := providers.NewRegistry(cfg.Kagent)
	if err != nil {
		return err
	}
	kc, err := kagent.New(kagent.FromSettings(cfg.Kagent))
	if err != nil {
		return err
	}
	taskSvc := newMCPTasks(cfg, pool, reg, kc, log)
	gh, err := newGitHubApp(cfg)
	if err != nil {
		return err
	}
	prSvc, mergeSvc := newPullRequestServices(pool, gh, log)
	issuesSvc := newIssuesService(pool, gh, log)
	q := dbq.New(pool)
	deny, err := webfetch.ParseDeny(cfg.WebFetchDenyCIDRs)
	if err != nil {
		return err
	}
	// The lease is DB-only and the operations service here carries no Kubernetes client or GitHub
	// seeder: this process only inserts and polls devloop_operations rows (see
	// internal/devloop's package doc); serve-api's instance, built in newDevloopOperations, is the
	// one that actually reaches Kubernetes and GitHub.
	srv := &mcpserver.Server{
		PRs:                  prSvc,
		Merge:                mergeSvc,
		Issues:               issuesSvc,
		Schedules:            schedules.NewAPI(schedules.NewService(cfg, pool, kc, reg, log)),
		Providers:            reg,
		CI:                   newCIService(pool, gh),
		DevLease:             &devloop.LeaseService{Pool: pool},
		DevOps:               &devloop.OperationsService{Pool: pool},
		DevTargets:           &devloop.TargetService{Pool: pool},
		Auth:                 &agentauth.Authenticator{Q: q, Depth: taskSvc.AuthDepth, Tokens: tokens},
		Tasks:                taskSvc,
		Transcripts:          transcripts.NewService(cfg, pool, transcripts.FromClient(kc), nil, log), // reads only; serve-api ingests
		Policy:               agentauth.Policy{MergeTools: bool(cfg.MergeToolsEnabled), DevLoop: bool(cfg.DevloopEnabled)},
		Queries:              q,
		Topics:               topics.NewService(pool),
		Pool:                 pool,
		Onboarding:           newOnboarding(cfg, pool, gh, log),
		WebFetch:             &webfetch.Fetcher{Deny: deny},
		WebFetchPerMinute:    cfg.WebFetchPerMinute,
		Log:                  log,
		AllowedHosts:         cfg.AllowedMCPHosts(),
		Dev:                  cfg.IsDev(),
		ScreenshotsPerMinute: cfg.Preview.ScreenshotsPerMinute,
	}
	// Preview screenshots need the headless browser and the preview hosts it signs in to.
	if cfg.Preview.ScreenshotBrowserURL != "" {
		signer, err := preview.NewSigner(cfg, pool)
		if err != nil {
			return err
		}
		srv.Previews, srv.Screenshots = signer, &screenshot.CDP{URL: cfg.Preview.ScreenshotBrowserURL}
		srv.Policy.Screenshots = true
	}
	handler, err := srv.Handler()
	if err != nil {
		return err
	}
	return httpx.Serve(ctx, log, "mcp", mcpAddr, handler)
}

// newMCPTasks builds this process's task service. Its agents' follow-ups and supervisor
// sends record a message for serve-api's delivery loop to send, so it has a session sender (that
// only writes rows) and reads kagent to refuse a send to a gone session, as the API does. It runs
// no task loops: those are serve-api's.
func newMCPTasks(cfg *config.Config, pool *pgxpool.Pool, reg *providers.Registry, kc *kagent.Client, log *slog.Logger) *tasks.Service {
	sess := sessions.NewService(cfg, pool, kc, reg, nil, nil, nil, log)
	return tasks.NewService(cfg, pool, reg, log, tasks.WithSender(sess),
		tasks.WithLivenessObserver(&tasks.KagentLiveness{Pool: pool, OwnerID: cfg.Identity.OwnerID, Sessions: sess, Kagent: kc}))
}
