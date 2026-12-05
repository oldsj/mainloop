package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/oldsj/mainloop/server/internal/agentauth"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/db/dbq"
	"github.com/oldsj/mainloop/server/internal/devloop"
	"github.com/oldsj/mainloop/server/internal/httpx"
	"github.com/oldsj/mainloop/server/internal/k8ssecrets"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/mcpserver"
	"github.com/oldsj/mainloop/server/internal/preview"
	"github.com/oldsj/mainloop/server/internal/providers"
	"github.com/oldsj/mainloop/server/internal/reconcile"
	"github.com/oldsj/mainloop/server/internal/schedules"
	"github.com/oldsj/mainloop/server/internal/screenshot"
	"github.com/oldsj/mainloop/server/internal/sessions"
	"github.com/oldsj/mainloop/server/internal/tasks"
	"github.com/oldsj/mainloop/server/internal/topics"
	"github.com/oldsj/mainloop/server/internal/transcripts"
	"github.com/oldsj/mainloop/server/internal/webfetch"
)

// serveMCP runs the MCP listener. It reads the database and never touches Kubernetes; agents
// authenticate with the kagent Actor JWT, checked against kagent's key set.
func serveMCP(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	tokens, err := agentauth.NewActorJWT(cfg.MCPActorJWT.Issuer, cfg.MCPActorJWT.JWKSURL, cfg.MCPActorJWT.Audience, cfg.MCPActorJWT.Claim)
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
	prSvc, mergeSvc := newPullRequestServices(cfg, pool, gh, kc, log)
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
		CI:                   newCIService(pool, gh),
		DevLease:             &devloop.LeaseService{Pool: pool},
		DevOps:               &devloop.OperationsService{Pool: pool},
		DevTargets:           &devloop.TargetService{Pool: pool},
		Auth:                 &agentauth.Authenticator{Q: q, Depth: taskSvc.AuthDepth, Tokens: tokens},
		Tasks:                taskSvc,
		Transcripts:          transcripts.NewService(cfg, pool, transcripts.FromClient(kc), nil, log), // reads only; serve-api ingests
		Policy:               agentauth.Policy{MergeTools: bool(cfg.MergeToolsEnabled), DevLoop: bool(cfg.DevloopEnabled), LockedAutoAgents: lockedAutoAgents(cfg)},
		Queries:              q,
		Topics:               topics.NewService(pool),
		Pool:                 pool,
		Onboarding:           newOnboarding(cfg, pool, gh, log),
		Privileged:           newPrivileged(cfg, pool, gh, log),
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

// newMCPTasks builds this process's task service. Its agents' follow-ups, steers and supervisor
// sends record a message for serve-api's delivery loop to send, so it has a session sender (that
// only writes rows) and reads kagent to refuse a send to a gone session, as the API does. It runs
// no task loops: those are serve-api's.
func newMCPTasks(cfg *config.Config, pool *pgxpool.Pool, reg *providers.Registry, kc *kagent.Client, log *slog.Logger) *tasks.Service {
	sess := sessions.NewService(cfg, pool, kc, reg, nil, nil, nil, log)
	return tasks.NewService(cfg, pool, reg, log, tasks.WithSender(sess),
		tasks.WithLivenessObserver(&tasks.KagentLiveness{Pool: pool, OwnerID: cfg.Identity.OwnerID, Sessions: sess, Kagent: kc}))
}

// newCredentials builds the one credential service of this process. In a cluster it publishes
// Secrets to the kagent namespace, and failing to reach Kubernetes stops startup: running on
// without it would silently leave revoked Secrets behind. Outside a cluster (local development)
// its Issue fails with [agentauth.ErrNotConfigured] and nothing cleans up, since there are no
// Secrets to clean.
func newCredentials(cfg *config.Config, pool *pgxpool.Pool, log *slog.Logger) (*agentauth.Credentials, error) {
	return newCredentialsWith(cfg, pool, log, func(ns string) (agentauth.SecretStore, error) {
		return k8ssecrets.NewInCluster(ns)
	})
}

func newCredentialsWith(cfg *config.Config, pool *pgxpool.Pool, log *slog.Logger, inCluster func(namespace string) (agentauth.SecretStore, error)) (*agentauth.Credentials, error) {
	var store agentauth.SecretStore = agentauth.Unconfigured{}
	if cfg.InCluster() {
		s, err := inCluster(cfg.Kagent.Namespace)
		if err != nil {
			return nil, fmt.Errorf("credentials: %w", err)
		}
		store = s
	} else {
		log.Warn("credential cleanup is off and credentials cannot be issued: not running in a cluster")
	}
	return agentauth.NewCredentials(pool, store, []byte(cfg.Identity.AgentTokenKey.Reveal()), cfg.CredentialSecretPrefix(), log), nil
}

// registerCredentials adds the cleanup loop to the runner when the credentials can reach
// Kubernetes.
func registerCredentials(cfg *config.Config, creds *agentauth.Credentials, runner *reconcile.Runner) {
	if cfg.InCluster() {
		creds.Register(runner)
	}
}

// lockedAutoAgents is the Agents declared to run Claude's auto permission mode, locked, as
// "namespace/name"; a bare name is in the kagent namespace.
func lockedAutoAgents(cfg *config.Config) []string {
	out := make([]string, 0, len(cfg.Kagent.LockedAutoAgents))
	for _, a := range cfg.Kagent.LockedAutoAgents {
		ns := a.Namespace
		if ns == "" {
			ns = cfg.Kagent.Namespace
		}
		out = append(out, ns+"/"+a.Name)
	}
	return out
}
