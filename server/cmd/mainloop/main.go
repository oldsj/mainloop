// Command mainloop is the Mainloop server binary. Each subcommand is one process role.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/oldsj/mainloop/server/internal/app"
	"github.com/oldsj/mainloop/server/internal/attention"
	"github.com/oldsj/mainloop/server/internal/config"
	"github.com/oldsj/mainloop/server/internal/db"
	"github.com/oldsj/mainloop/server/internal/devloop"
	"github.com/oldsj/mainloop/server/internal/environments"
	"github.com/oldsj/mainloop/server/internal/events"
	"github.com/oldsj/mainloop/server/internal/github"
	"github.com/oldsj/mainloop/server/internal/gittoken"
	"github.com/oldsj/mainloop/server/internal/health"
	"github.com/oldsj/mainloop/server/internal/hitl"
	"github.com/oldsj/mainloop/server/internal/httpx"
	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/metrics"
	"github.com/oldsj/mainloop/server/internal/notify"
	"github.com/oldsj/mainloop/server/internal/preview"
	"github.com/oldsj/mainloop/server/internal/progress"
	"github.com/oldsj/mainloop/server/internal/projects"
	"github.com/oldsj/mainloop/server/internal/providers"
	"github.com/oldsj/mainloop/server/internal/reconcile"
	"github.com/oldsj/mainloop/server/internal/schedules"
	"github.com/oldsj/mainloop/server/internal/screenshot"
	"github.com/oldsj/mainloop/server/internal/sessions"
	"github.com/oldsj/mainloop/server/internal/tasks"
	"github.com/oldsj/mainloop/server/internal/transcripts"
	"github.com/oldsj/mainloop/server/internal/workspaces"
)

const (
	exitFailure = 1

	mcpAddr = ":8002"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitFailure
	}
	switch cmd := args[0]; cmd {
	case "serve-api", "serve-mcp":
		log := slog.New(slog.NewJSONHandler(stdout, nil))
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		if err := serve(ctx, cmd, log); err != nil {
			log.Error("exiting", "command", cmd, "error", err.Error())
			return exitFailure
		}
		return 0
	case "migrate":
		return runMigrate(args[1:], stdout, stderr)
	case "kagent-probe":
		return runKagentProbe(context.Background(), stdout, stderr)
	case "sweep-orphans":
		return workspaces.RunSweepOrphans(context.Background(), args[1:], stdout, stderr)
	case "smoke":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		return runSmoke(ctx, args[1:], stdout, stderr)
	case "canary":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		return runCanary(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		usage(stderr)
		return exitFailure
	}
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: mainloop <command>

commands:
  serve-api       owner API on :8000, Prometheus metrics on :9100 (MAINLOOP_METRICS_ADDR)
  serve-mcp       MCP listener on :8002
  migrate         up | status | reset the database schema
  sweep-orphans   list kagent Sessions Mainloop created and no longer references (--delete removes them;
                  --forget-agent ns/name drops an Agent from the swept set)
  smoke           --read-only: probe a running Mainloop (no quota); --live --budget N: one task from chat to merge
  canary          one cheap synthetic turn per --target; ntfy alert when one fails or is slow
  kagent-probe    read-only check that kagent answers (GetAgent and ListSessions)
`)
}

func serve(ctx context.Context, cmd string, log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	switch cmd {
	case "serve-api":
		return serveAPI(ctx, cfg, log)
	case "serve-mcp":
		return serveMCP(ctx, cfg, log)
	}
	return errors.New("unreachable")
}

func serveAPI(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	pool, err := db.NewPool(ctx, cfg, db.WithMaxConns(db.APIMaxConns))
	if err != nil {
		return err
	}
	defer pool.Close()

	// Every service is built here, once, with its collaborators as constructor arguments; nothing is
	// assigned to a service afterwards. Two links would otherwise be circular, and each is broken at
	// its narrow end: the workspace service reads the delivery ledger (sessions.Ledger) instead of the
	// session service, and the health recovery sweep receives the session service's agent resolver
	// when it is registered instead of when the health service is built.
	hub := events.NewHub(log, cfg.Events.SubscriberBuffer)
	gh, err := newGitHubApp(cfg)
	if err != nil {
		return err
	}
	kc, err := kagent.New(kagent.FromSettings(cfg.Kagent))
	if err != nil {
		return err
	}
	reg, err := providers.NewRegistry(cfg.Kagent)
	if err != nil {
		return err
	}
	creds, err := newCredentials(cfg, pool, log)
	if err != nil {
		return err
	}
	attn := attention.NewService(cfg, pool, log)

	var remote projects.Remote // nil when no GitHub App is configured
	if gh != nil {
		remote = gh
	}
	projectSvc := projects.NewService(cfg, pool, remote, attn.NeedsOwner, log)
	var wsOpts []workspaces.Option
	var sessOpts []sessions.ServiceOption
	if gh != nil {
		// A workspace kagent prepares starts from one exact commit, so its base ref is resolved here.
		wsOpts = append(wsOpts, workspaces.WithRefs(gh))
		// Agent dotfiles are read server-side through the App and pinned to each Session; agents
		// get only the exported bundle, never access to the repository.
		exports := newDotfilesExports(pool, gh, log)
		wsOpts = append(wsOpts, workspaces.WithDotfiles(exports))
		sessOpts = append(sessOpts, sessions.WithDotfiles(exports))
	}
	ledger := sessions.NewLedger(cfg, pool)
	// Every path that deletes a kagent Session copies its finished turns first. The ingester learns
	// which Agent runs a session from the sessions service, built below.
	transcriptSvc := transcripts.NewService(cfg, pool, transcripts.FromClient(kc), nil, log)
	kcDel := transcripts.NewFlushingKagent(kc, transcriptSvc)
	wsSvc := workspaces.New(cfg, pool, kcDel, reg, creds, ledger, projectSvc, log, wsOpts...)
	healthSvc := health.NewService(cfg, pool, kc, log)
	live := progress.New(hub)
	svc := sessions.NewService(cfg, pool, kcDel, reg, creds, healthSvc, wsSvc, live, log, sessOpts...)
	transcriptSvc.Agents = svc
	hitlSvc := hitl.NewService(cfg, pool, hitl.FromClient(kc), svc, svc, svc, log)
	schedSvc := schedules.NewService(cfg, pool, kc, reg, log)
	previews, err := preview.New(cfg, pool, wsSvc, kc, log)
	if err != nil {
		return err
	}
	liveRelay := preview.NewLive(previews, svc, []byte(cfg.Identity.AgentTokenKey.Reveal()), cfg.FrontendOrigin(), cfg.IsDev(), log)
	taskOpts := []tasks.Option{
		tasks.WithRuntimes(wsSvc, svc),
		tasks.WithStopObserver(&tasks.KagentStops{Pool: pool, OwnerID: cfg.Identity.OwnerID, Sessions: svc, Kagent: kc, Liveness: kc, Deleter: kcDel}),
		tasks.WithLivenessObserver(&tasks.KagentLiveness{Pool: pool, OwnerID: cfg.Identity.OwnerID, Sessions: svc, Kagent: kc, Activity: ledger}),
	}
	if gh != nil {
		taskOpts = append(taskOpts, tasks.WithObserver(tasks.GitHubObserver(&github.TaskObserver{App: gh})), tasks.WithBranches(gh))
	}
	taskSvc := tasks.NewService(cfg, pool, reg, log, taskOpts...)
	prSvc, mergeSvc := newPullRequestServices(cfg, pool, gh, kc, log)
	// The CI service serves the verification routes and runs the watch loop; watch_checks rows are
	// written by the MCP process. Nil without a GitHub App.
	ciSvc := newCIService(pool, gh)
	issuesSvc := newIssuesService(pool, gh, log)
	if ciSvc != nil {
		ciSvc.Sender = svc
	}

	authn, err := newAuthenticator(cfg, pool, log)
	if err != nil {
		return err
	}
	handler, err := app.New(app.Deps{
		Config: cfg, Log: log, DB: pool, Pool: pool, Hub: hub, Live: live,
		Providers: reg, Projects: projectSvc, Tasks: taskSvc, Workspaces: wsSvc, Sessions: svc, Preview: previews, LiveRelay: liveRelay,
		HITL: hitlSvc, Attention: attn, Health: healthSvc, Schedules: schedSvc, Merge: mergeSvc, Transcripts: transcriptSvc,
		Devloop: &devloop.LeaseService{Pool: pool}, DevloopTargets: &devloop.TargetService{Pool: pool}, CI: ciSvc,
		Auth: authn,
	}).Handler()
	if err != nil {
		return err
	}

	g, gctx := errgroup.WithContext(ctx)
	// Long-lived SSE streams never finish on their own, so the HTTP server's graceful shutdown
	// would wait out its full timeout for them. Ending them first lets it drain at once.
	stopStreams := context.AfterFunc(gctx, hub.Close)
	defer stopStreams()

	notifier := reconcile.NewNotifier(pool, log)
	source := &events.Source{
		Pool: pool, Hub: hub, Log: log,
		Wake: notifier.Subscribe(events.Channel), Poll: cfg.Events.PollInterval.Duration(),
	}
	runner := reconcile.NewRunner(pool, log, notifier)
	runner.AddSweep(projectSvc.MetadataSweep())
	if gh != nil && cfg.InCluster() {
		// Agent Git: the installation token in the one Secret infra's egress injects (docs/specs/agent-git.md).
		store, err := gittoken.NewInCluster(cfg.GitToken)
		if err != nil {
			return err
		}
		runner.AddSweep((&gittoken.Refresher{Pool: pool, OwnerID: cfg.Identity.OwnerID, Minter: gh, Store: store, Log: log}).Sweep())
	}
	runner.AddSweep(newProposalApplier(cfg, pool, projectSvc, ciSvc, gh, log).Sweep())
	runner.AddSweep(events.PruneSweep(pool, time.Duration(cfg.Events.RetentionHours)*time.Hour))
	runner.AddSweep(screenshot.RetainSweep(pool))
	wsSvc.Register(runner)
	registerCredentials(cfg, creds, runner)
	runner.Add(svc.DeliveryLoop())
	runner.Add(svc.SteerLoop())
	runner.AddSweep(svc.EnsureSweep())
	runner.AddSweep(svc.ResolveCreatesSweep())
	runner.AddSweep(svc.CancelSweep())
	runner.AddSweep(svc.PromoteStrandedQueuedSweep())
	runner.AddSweep(svc.RestartSweep())
	runner.AddSweep(svc.DotfilesRefreshSweep())
	runner.AddSweep(svc.StallSweep())
	runner.AddSweep(svc.CheckpointSweep())
	runner.AddSweep(svc.ForkSweep())
	runner.Add(hitlSvc.ResponseLoop())
	runner.AddSweep(hitlSvc.ObserverSweep())
	runner.AddSweep(attn.Sweep())
	runner.AddSweep(healthSvc.RecoverSweep(svc))
	runner.AddSweep(healthSvc.RetainSweep())
	transcriptSvc.Register(runner)
	runner.AddSweep(schedSvc.Sweep())
	runner.AddSweep(environments.NewAPI(cfg, pool, nil).Service.FollowSweep(cfg.Identity.OwnerID))
	apnsSvc, err := newAPNs(cfg, pool, attn, log)
	if err != nil {
		return err
	}
	if cfg.Ntfy.Enabled() || apnsSvc != nil {
		// Notifications are written whenever a channel is on; ntfy sends them when it is on.
		(&notify.Service{
			Pool: pool, OwnerID: cfg.Identity.OwnerID, Log: log,
			URL: cfg.Ntfy.URL, Topic: cfg.Ntfy.Topic, Token: cfg.Ntfy.Token.Reveal(),
			AppURL: cfg.Server.FrontendScheme + "://" + cfg.Server.FrontendDomain,
		}).Register(runner)
	}
	if apnsSvc != nil {
		apnsSvc.Register(runner)
	}
	previews.Register(runner)
	taskSvc.Register(runner)
	devOps, err := newDevloopOperations(cfg, pool)
	if err != nil {
		return err
	}
	if devOps != nil {
		devOps.Register(runner)
	}
	if ciSvc != nil {
		runner.Add(ciSvc.WatchLoop())
	}
	if issuesSvc != nil {
		runner.Add(issuesSvc.Loop())
	}
	if prSvc != nil {
		runner.Add(prSvc.Loop())
		// Merges run only where the merge tools are on: nothing else creates a candidate.
		if cfg.MergeToolsEnabled {
			runner.Add(mergeSvc.Loop())
			runner.AddSweep(mergeSvc.CompletionSweep())
		}
	}

	g.Go(func() error { return notifier.Run(gctx) })
	g.Go(func() error { return source.Run(gctx) })
	g.Go(func() error { return runner.Run(gctx) })
	if cfg.Sessions.MainAlwaysWarm {
		// The main thread never sleeps (docs/specs/sessions.md, "Always warm").
		g.Go(func() error { liveRelay.Keep(gctx, svc); return nil })
	}
	g.Go(func() error { return httpx.Serve(gctx, log, "api", cfg.ListenAddr(), handler) })
	if addr := cfg.MetricsListenAddr(); addr != "" {
		// Only serve-api serves metrics: the processes share a pod, and the values come from the
		// database whichever process wrote them.
		m := &metrics.Handler{Pool: pool, Log: log, Limits: metrics.Limits{
			Base: cfg.Tasks.MaxChildrenGlobal, Overflow: cfg.Tasks.MaxChildrenOverflow,
		}}
		g.Go(func() error { return httpx.Serve(gctx, log, "metrics", addr, m) })
	}
	return g.Wait()
}
