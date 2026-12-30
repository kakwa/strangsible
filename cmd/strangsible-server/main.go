// Command strangsible-server runs the strangsible server: "serve" runs the master,
// which spawns workers owning embedded Ansible interpreters and dispatching playbook runs over unix sockets.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/housekeeping"
	"github.com/kakwa/strangsible/controller/jobmanager"
	"github.com/kakwa/strangsible/controller/jobqueue"
	"github.com/kakwa/strangsible/controller/jobworker"
	"github.com/kakwa/strangsible/controller/project_manager"
	"github.com/kakwa/strangsible/controller/sandbox"
	"github.com/kakwa/strangsible/controller/ssh"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/cipher"
	"github.com/kakwa/strangsible/utils/logging"
	"github.com/kakwa/strangsible/version"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

var (
	serverConfigPath    string
	projectConfigPath   string
	socketPath          string
	sandboxManifestPath string
	runtimeDir          string
	workerID            int
)

func main() {
	if err := rootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "strangsible-server",
		Short:         "Run Strangsible Ansible controler server/helpers.",
		SilenceErrors: true,
		SilenceUsage:  true,
	}

	root.AddCommand(serveCmd())
	root.AddCommand(userCmd())
	root.AddCommand(workerCmd())
	root.AddCommand(versionCmd())
	return root
}

// commandContext returns cmd's context when set, falling back to context.Background.
func commandContext(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

// serveCmd starts the master process: it spawns the worker child processes,
// schedules the playbook runs and serves the HTTP API and web UI.
func serveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the Strangsible server (master process).",
		RunE:  run,
	}
	cmd.Flags().StringVarP(&serverConfigPath, "server-config", "s", "", "path to the server configuration file")
	cmd.Flags().StringVarP(&projectConfigPath, "project-config", "p", "", "path to the project configuration file")
	_ = cmd.MarkFlagRequired("server-config")
	_ = cmd.MarkFlagRequired("project-config")
	return cmd
}

// workerCmd is the subcommand for a worker child process, typically run by the master:
// it serves the worker JSON-RPC API over a unix socket.
func workerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worker",
		Short: "Run as a worker child process (started by the master, not for direct use).",
		RunE:  runWorker,
	}
	cmd.Flags().StringVar(&socketPath, "socket", "", "unix socket path to serve the worker JSON-RPC API on (required)")
	cmd.Flags().IntVar(&workerID, "worker-id", -1, "stable id of the worker slot assigned by the master (required)")
	cmd.Flags().StringVarP(&serverConfigPath, "server-config", "s", "", "path to the server configuration file")
	cmd.Flags().StringVarP(&projectConfigPath, "project-config", "p", "", "path to the project configuration file")
	cmd.Flags().StringVar(&sandboxManifestPath, "sandbox", "", "Landlock manifest written by the master (internal use)")
	cmd.Flags().StringVar(&runtimeDir, "runtime-dir", "", "per-project runtime directory for this worker's Ansible plugins and SSH bridge lock (internal use)")
	_ = cmd.MarkFlagRequired("socket")
	_ = cmd.MarkFlagRequired("worker-id")
	_ = cmd.MarkFlagRequired("server-config")
	_ = cmd.MarkFlagRequired("project-config")
	return cmd
}

// versionCmd prints the build information stamped into the binary at link
// time (see the version package).
func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the server version and build information.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		},
	}
}

func run(cmd *cobra.Command, args []string) error {
	conf, err := cfg.Load(serverConfigPath, projectConfigPath)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	lg, err := logging.New(conf.Server.LogLevel)
	if err != nil {
		return err
	}
	defer func() { _ = lg.Sync() }()

	logConfigWarnings(logging.WithComponent(lg, logging.ComponentConfig), conf.Warnings)

	// Set river (job scheduler) log level
	riverLG, err := logging.New(conf.Server.RiverLogs.Level)
	if err != nil {
		return err
	}
	defer func() { _ = riverLG.Sync() }()

	// Set GORM's SQL log level.
	dbQueryLG, err := logging.New(conf.Server.DatabaseLogs.Level)
	if err != nil {
		return err
	}
	defer func() { _ = dbQueryLG.Sync() }()

	// Create logger for each component
	apiLG := logging.WithComponent(lg, logging.ComponentAPI)
	dbLG := logging.WithComponent(lg, logging.ComponentDB)
	managerLG := logging.WithComponent(lg, logging.ComponentWorkerManager)

	ctx, stop := signal.NotifyContext(commandContext(cmd), os.Interrupt, syscall.SIGTERM)

	var (
		d               *store.DB
		mgr             *jobmanager.Manager
		jobQueue        *jobqueue.Client
		initialSyncDone chan struct{}
		syncCtx         context.Context
		cancelSync      context.CancelFunc
	)
	// fail stops everything started so far, in reverse order, before
	// returning err.
	fail := func(format string, err error) error {
		stop()
		if cancelSync != nil {
			cancelSync()
		}
		if initialSyncDone != nil {
			<-initialSyncDone
		}
		if jobQueue != nil {
			jobQueue.Close()
		}
		if d != nil {
			warnOn(dbLG, "failed to close store", d.Close())
		}
		if mgr != nil {
			warnOn(managerLG, "failed to stop workers", mgr.Stop())
		}
		return fmt.Errorf(format, err)
	}

	// The database opens before the project sync: SSH git remotes read their client keys and
	// host key decisions from the stored pool, and project rows must exist before a sync resolves them.
	d, err = openEncryptedStore(ctx, conf.Server.Database.DSN, conf.Server.Encryption.Key, lg, dbQueryLG)
	if err != nil {
		return fail("failed to open database: %w", err)
	}

	// Git-backed projects are cloned into their configured path and pinned to their tracked ref. A
	// failure is reported, not fatal: the project can be synced later via the project hook endpoint.
	projectMgr := project_manager.New(conf.Projects, apiLG.Desugar(), d, d)

	// project.yml is the source of truth: replace database rows first so IDs, options and the
	// stored key pool match the live configuration before the initial sync reads them.
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = d.SyncProjects(dctx, projectMgr.Projects())
	cancel()
	if err != nil {
		return fail("failed to load projects into database: %w", err)
	}

	// Spawn the worker child processes that actually run the playbooks.
	binPath, err := os.Executable()
	if err != nil {
		return fail("resolve executable path: %w", err)
	}
	workerOpts, err := workerOptions(conf, projectMgr.Projects(), lg)
	if err != nil {
		return fail("failed to build worker options: %w", err)
	}
	// Machine tokens for the workers: one per project, generated in memory and
	// handed to each worker as STRANGSIBLE_TOKEN at spawn. The strangsible_secret
	// lookup plugin uses it to read the project's secrets from this server's API;
	// the token is valid for that project only and dies with the server process.
	workerTokens := auth.NewWorkerTokens()
	workerOpts = append(workerOpts, jobmanager.WithWorkerEnv(func(project string) map[string]string {
		if project == "" {
			return nil // shared pool: no single project to scope a token to
		}
		tok, terr := workerTokens.Token(project)
		if terr != nil {
			managerLG.Errorw("failed to generate worker token", "project", project, "error", terr)
			return nil
		}
		return map[string]string{"STRANGSIBLE_TOKEN": tok.Raw}
	}))
	workdir := conf.Server.WorkdirPath(serverConfigPath)
	mgr, err = jobmanager.NewManager(ctx, binPath, serverConfigPath, projectConfigPath, conf.Server.Workers, lg, append(workerOpts, jobmanager.WithWorkdir(workdir))...)
	if err != nil {
		return fail("failed to start workers: %w", err)
	}
	// Supervise the pool: a worker that dies or stops answering health
	// pings is restarted (with backoff) by the manager.
	mgr.Start(ctx)
	go func() {
		<-mgr.Down()
		managerLG.Errorw("a worker slot is permanently down; playbook runs will fail until the master is restarted")
	}()

	var st store.Store = d
	var users auth.UserStore = d.Users()
	var tokens auth.TokenStore = d.Tokens()
	var sessions auth.SessionStore = d.Sessions()

	apr := ansible_playbook_wrapper.NewAnsible(projectMgr.Projects(), mgr, st, lg)

	initialSyncDone = make(chan struct{})
	syncCtx, cancelSync = context.WithCancel(ctx)
	defer cancelSync()
	if projectMgr.HasGit() {
		go func() {
			defer close(initialSyncDone)
			if err := projectMgr.InitialSync(syncCtx); err != nil {
				apiLG.Errorw("project sync failed at startup", "error", err)
			}
			if syncCtx.Err() != nil {
				return
			}
			dctx, cancel := context.WithTimeout(syncCtx, 15*time.Second)
			defer cancel()
			if err := d.SyncProjects(dctx, projectMgr.Projects()); err != nil {
				apiLG.Errorw("failed to refresh projects in database", "error", err)
			}
			apr.UpdateProjects(projectMgr.Projects())
		}()
	} else {
		close(initialSyncDone)
	}

	// Playbook runs flow through a postgres-backed River queue; a River client in this process
	// dispatches them to the worker pool, and the scheduler below decides when each pair runs.
	jobQueue, err = jobqueue.Open(ctx, conf.Server.Database.DSN, conf.Server.Workers, func(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) error {
		return apr.Trigger(ansible_playbook_wrapper.WithCheck(ansible_playbook_wrapper.WithRunID(ctx, runID), check), project, playbook)
	}, riverLG)
	if err != nil {
		return fail("failed to initialize job queue: %w", err)
	}
	jobProvider, runScheduled := scheduleCallbacks(projectMgr, st, jobQueue, conf.Server.ScheduleJitter, lg)
	sched := jobqueue.New(conf.Server.Schedule, jobProvider, runScheduled, lg)
	var syncer project_manager.Syncer
	if projectMgr.HasGit() {
		syncer = projectMgr
	}
	// The controller macro groups the components the API talks to.
	ctl := &controller.Controller{
		Applier:  apr,
		Store:    st,
		Enqueuer: jobQueue,
		Syncer:   syncer,
	}
	// The authenticator macro groups the login/authorization dependencies. Local user login is gated
	// by auth.local.enabled; the LDAP and OAuth2 clients are only built when their blocks are enabled.
	authn := &api.Authenticator{
		Users:        users,
		Tokens:       tokens,
		Sessions:     sessions,
		WorkerTokens: workerTokens,
	}
	if conf.Server.Auth.Roles.Enabled() {
		// Per-project group mappings come from each project's own project.yml
		// entry (ProjectSpec.Roles); they raise the role for that project only.
		projectRoles := map[string]map[string]string{}
		for _, p := range conf.Projects {
			if len(p.Roles) > 0 {
				projectRoles[p.Name] = p.Roles
			}
		}
		rs, rerr := auth.NewRoleSettings(conf.Server.Auth.Roles.Default, conf.Server.Auth.Roles.Groups, projectRoles)
		if rerr != nil {
			return fail("failed to parse role settings: %w", rerr)
		}
		authn.Roles = rs
	}
	if conf.Server.Auth.LDAP.Enabled {
		l, lerr := auth.NewLDAPClient(conf.Server.Auth.LDAP.ToAuthConfig())
		if lerr != nil {
			return fail("failed to initialize LDAP client: %w", lerr)
		}
		authn.LDAP = l
	}
	if conf.Server.Auth.OAuth2.Enabled {
		o, oerr := auth.NewOAuth2Client(conf.Server.Auth.OAuth2.ToAuthConfig())
		if oerr != nil {
			return fail("failed to initialize OAuth2 client: %w", oerr)
		}
		authn.OAuth2 = o
	}
	srv := api.New(&conf.Server, ctl, authn, lg)
	srv.SetSyncState(func() bool {
		select {
		case <-initialSyncDone:
			return false
		default:
			return true
		}
	})

	done := make(chan struct{})
	go func() {
		sched.Run(ctx)
		close(done)
	}()

	retentionDone := housekeeping.Start(ctx,
		housekeeping.NewRetention(st, conf.Server.Retention, projectMgr.Projects, dbLG.Desugar()))
	cleanupDone := housekeeping.Start(ctx,
		housekeeping.NewHostCleanup(st, conf.Server.HostCleanup, projectMgr.Projects, dbLG.Desugar()))
	// Git-backed projects with git.sync_interval pull on that interval; a changed checkout refreshes
	// the database rows and the applier's project view so playbooks match the fresh checkout.
	gitSyncDone := housekeeping.NewGitSync(projectMgr,
		func(rctx context.Context) error {
			dctx, cancel := context.WithTimeout(rctx, 15*time.Second)
			defer cancel()
			if err := d.SyncProjects(dctx, projectMgr.Projects()); err != nil {
				return err
			}
			apr.UpdateProjects(projectMgr.Projects())
			return nil
		}, dbLG.Desugar()).Start(ctx)

	// The queue runs on its own context, not the signal context: a SIGTERM
	// must not hard-cancel in-flight runs; Stop drains them.
	queueCtx, cancelQueue := context.WithCancel(context.Background())
	defer cancelQueue()
	if err := jobQueue.Start(queueCtx); err != nil {
		return fail("failed to start job queue: %w", err)
	}

	apiLG.Infow("starting strangsible",
		"addr", conf.Server.ListenAddr,
		"default_schedule", conf.Server.Schedule,
		"scheduled_jobs", len(jobProvider()),
		"workers", conf.Server.Workers,
		"queue", "river",
		"projects", apr.ProjectNames(),
	)
	if err := srv.ListenAndServe(ctx); err != nil {
		apiLG.Errorw("server failed", "error", err)
	}
	shutdown(stop, done, retentionDone, cleanupDone, gitSyncDone, initialSyncDone, mgr, st, jobQueue, lg)
	apiLG.Infow("strangsible stopped")
	return err
}

// openEncryptedStore parses the server encryption key and opens the store.
func openEncryptedStore(ctx context.Context, dsn, key string, lg, dbQueryLG *zap.Logger) (*store.DB, error) {
	c, err := cipher.NewFromBase64(key)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return store.Open(dctx, dsn, store.WithLogger(lg), store.WithQueryLogger(dbQueryLG), store.WithCipher(c))
}

// workerOptions builds the manager options: workers are always pinned to projects, and when
// sandboxing is enabled a Landlock manifest is applied to each worker process.
func workerOptions(conf cfg.Config, projects []cfg.ProjectConfig, lg *zap.Logger) ([]jobmanager.ManagerOption, error) {
	names := make([]string, 0, len(projects))
	for _, t := range projects {
		names = append(names, t.Name)
	}
	opts := []jobmanager.ManagerOption{jobmanager.WithProjects(names)}
	if !conf.Server.Sandbox.IsEnabled() {
		return opts, nil
	}
	if !sandboxing.KernelSupported() {
		logging.WithComponent(lg, logging.ComponentWorkerManager).
			Warnw("Landlock is not supported by this kernel: project sandboxing will not be enforced")
	}
	manifests, err := sandboxing.Build(conf.Server.Sandbox, projects, serverConfigPath, projectConfigPath, conf.Server.Database.DSN)
	if err != nil {
		return nil, fmt.Errorf("build sandbox policies: %w", err)
	}
	return append(opts, jobmanager.WithSandbox(manifests)), nil
}

// scheduleCallbacks returns the job provider (reads the live project list per reconcile, so git-
// backed projects gain playbooks only after a sync), the callback, and serverJitter (server.yml's schedule_jitter, last level of jitter inheritance).
func scheduleCallbacks(projectMgr *project_manager.Manager, st store.Store, jobQueue *jobqueue.Client, serverJitter *time.Duration, lg *zap.Logger) (func() []jobqueue.Job, func(context.Context, string, string) error) {
	provider := func() []jobqueue.Job {
		var jobs []jobqueue.Job
		for _, t := range projectMgr.Projects() {
			for _, pb := range t.Playbooks {
				jobs = append(jobs, jobqueue.Job{
					Project:  t.Name,
					Playbook: pb.Name,
					Schedule: pb.Schedule,
					Jitter:   jobJitter(pb.ScheduleJitter, t.ScheduleJitter, serverJitter),
				})
			}
		}
		return jobs
	}
	runScheduled := func(ctx context.Context, project, playbook string) error {
		// A failed SSH connection cannot be fixed by another scheduled run a
		// minute later. Manual triggers bypass this check.
		if !jobQueue.ScheduledRunAllowed(project, playbook) {
			logging.WithComponent(lg, logging.ComponentRiverQueue).Debugw(
				"skipping scheduled run during ssh backoff",
				"project", project, "playbook", playbook)
			return nil
		}
		_, err := controller.TriggerRun(ctx, st, jobQueue,
			controller.RunRequest{Project: project, Playbook: playbook},
			logging.WithComponent(lg, logging.ComponentRiverQueue))
		if errors.Is(err, jobqueue.ErrRunInFlight) {
			// A manual run (or an earlier tick's run) is still in flight
			// for this pair; skip this one.
			logging.WithComponent(lg, logging.ComponentRiverQueue).Debugw(
				"skipping scheduled run, one is already in flight",
				"project", project, "playbook", playbook)
			return nil
		}
		return err
	}
	return provider, runScheduled
}

// jobJitter resolves one job's effective jitter window: the playbook's own window, else the
// project's, else the server default; a nil pointer means "inherit" at that level.
func jobJitter(playbook, project, server *time.Duration) time.Duration {
	for _, j := range []*time.Duration{playbook, project, server} {
		if j != nil {
			return *j
		}
	}
	return 0
}

// runWorker serves the worker JSON-RPC API inside a worker child process.
func runWorker(cmd *cobra.Command, args []string) error {
	if socketPath == "" {
		return errors.New("--socket is required")
	}
	if workerID < 0 {
		return errors.New("--worker-id is required and must be non-negative")
	}

	// A sandboxed worker is pinned to one project. Its manifest is read and applied before any SSH
	// manager or embedded interpreter is created, so no sibling project's credentials enter the process.
	var manifest sandboxing.Manifest
	if sandboxManifestPath != "" {
		var err error
		manifest, err = sandboxing.ReadFile(sandboxManifestPath)
		if err != nil {
			return err
		}
		sandboxing.SetEnv(manifest.Env)
	}

	conf, err := cfg.Load(serverConfigPath, projectConfigPath)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	if manifest.Project != "" {
		owned := make([]cfg.ProjectConfig, 0, 1)
		for _, t := range conf.Projects {
			if t.Name == manifest.Project {
				owned = append(owned, t)
			}
		}
		if len(owned) != 1 {
			return fmt.Errorf("sandbox manifest names unknown project %q", manifest.Project)
		}
		conf.Projects = owned
	}

	lg, err := logging.New(conf.Server.LogLevel)
	if err != nil {
		return err
	}
	defer func() { _ = lg.Sync() }()

	logConfigWarnings(logging.WithComponent(lg, logging.ComponentConfig), conf.Warnings)

	// The worker's GORM statements (SSH key lookups on every dial) log at the
	// configured database_logs level.
	dbQueryLG, err := logging.New(conf.Server.DatabaseLogs.Level)
	if err != nil {
		return err
	}
	defer func() { _ = dbQueryLG.Sync() }()

	// Components created here inherit the worker id and pid, so their log entries can be matched
	// with the manager's logs even when the slot's process is restarted.
	workerBase := logging.WithWorker(lg, workerID)
	workerQueryLG := logging.WithWorker(dbQueryLG, workerID)
	workerLG := logging.WithComponent(workerBase, logging.ComponentWorker)

	if sandboxManifestPath != "" {
		if !sandboxing.KernelSupported() {
			workerLG.Warnw("Landlock is not supported by this kernel: sandboxing is not enforced")
		}
		if err := sandboxing.Apply(manifest); err != nil {
			return fmt.Errorf("apply sandbox: %w", err)
		}
	}

	// The worker's managers consult the stored private keys on every dial, so the store opens before
	// the transport; project rows are resolved lazily per dial (the startup sync may still be in flight).
	keyOpts := []store.OpenOption{store.WithLogger(workerBase), store.WithQueryLogger(workerQueryLG)}
	// The worker reads the same rows as the master, so the same cipher is required; the key is
	// required in server.yml and validated at config load.
	c, cerr := cipher.NewFromBase64(conf.Server.Encryption.Key)
	if cerr != nil {
		return fmt.Errorf("failed to parse encryption key: %w", cerr)
	}
	keyOpts = append(keyOpts, store.WithCipher(c))
	sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	keyStore, err := store.Open(sctx, conf.Server.Database.DSN, keyOpts...)
	cancel()
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = keyStore.Close() }()

	// The worker shares the master's checkouts and secrets store; it never syncs git, so it passes no key store.
	projectMgr := project_manager.New(conf.Projects, workerBase, nil, keyStore)
	if err := projectMgr.Reload(); err != nil {
		workerLG.Warnw("failed to resolve projects at startup; will retry when a run needs them", "error", err)
	}

	buildProviders := func() map[string]ssh.SignerProvider {
		providers := map[string]ssh.SignerProvider{}
		for _, t := range projectMgr.Projects() {
			for _, pb := range t.Playbooks {
				providers[pb.SSHKey()] = ssh.NewStoredKeyProvider(keyStore, t.Name)
			}
		}
		return providers
	}
	multi, err := ssh.BuildMulti(projectMgr.Projects(), buildProviders(), keyStore)
	if err != nil {
		return fmt.Errorf("failed to initialize SSH transport: %w", err)
	}
	defer multi.Close()

	// refresh re-resolves projects and swaps in SSH managers for playbooks that appeared after
	// startup; it runs on demand for unknown scopes, so the worker heals itself instead of failing.
	refresh := func() error {
		if rerr := projectMgr.Reload(); rerr != nil {
			// Reload keeps the previous playbook list for projects that
			// failed; rebuilding below still picks up whatever resolved.
			workerLG.Warnw("worker project reload incomplete", "error", rerr)
		}
		next, berr := ssh.BuildMulti(projectMgr.Projects(), buildProviders(), keyStore)
		if berr != nil {
			return berr
		}
		multi.Replace(next)
		return nil
	}

	// The worker's runtime files go to its per-project runtime directory when the master assigned
	// one (always for pinned workers); otherwise to a private scratch dir when sandboxed, else the workdir.
	workdir := conf.Server.WorkdirPath(serverConfigPath)
	switch {
	case runtimeDir != "":
		workdir = runtimeDir
	case sandboxManifestPath != "":
		if tmp := os.Getenv("TMPDIR"); tmp != "" {
			workdir = tmp
		}
	}
	// The strangsible_secret lookup talks to this server's REST API when no
	// STRANGSIBLE_URL is set; expose the listen address as a URL the embedded
	// interpreter can read. It must be set before NewRunner so it is in the
	// environment when CPython snapshots os.environ at startup.
	if url := localServerURL(conf.Server); url != "" {
		if err := os.Setenv("STRANGSIBLE_LOCAL_URL", url); err != nil {
			return fmt.Errorf("set STRANGSIBLE_LOCAL_URL: %w", err)
		}
	}

	runner, err := ansible_playbook_wrapper.NewRunner(multi, workdir)
	if err != nil {
		return fmt.Errorf("failed to initialize embedded Python: %w", err)
	}
	defer runner.Close()

	// The store resolves the stored facts of every project host for runs that opt into external facts;
	// only the flag crosses the wire — the facts themselves stay in this process.
	srv := jobworker.NewRPCServer(jobworker.NewServer(runner, multi, workdir, workerBase).WithExternalFacts(keyStore).WithRefresh(refresh))

	ctx, stop := signal.NotifyContext(commandContext(cmd), os.Interrupt, syscall.SIGTERM)
	defer stop()

	workerLG.Infow("starting worker", "socket", socketPath)
	return jobworker.Serve(ctx, socketPath, srv, workerBase, 10*time.Second)
}

// localServerURL builds the URL the worker's embedded lookup plugins use to reach this
// server's REST API, derived from the configured listen address. Wildcard and empty hosts
// resolve to loopback, IPv6 literals keep their brackets, and the scheme follows the TLS
// setting. It returns "" when the listen address cannot be parsed, leaving the plugin to
// fall back to its own default.
func localServerURL(srv cfg.ServerConfig) string {
	host, port, err := net.SplitHostPort(srv.ListenAddr)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		// A wildcard bind is reachable on loopback from this host.
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // bracket a bare IPv6 literal for the URL authority
	}
	scheme := "http"
	if srv.TLS.Enabled {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s:%s", scheme, host, port)
}

// shutdown stops the scheduler, drains the job queue (waiting for in-flight runs to finish and be
// recorded), then terminates workers and closes the store: in-progress runs still write to it.
func shutdown(stop context.CancelFunc, done, retentionDone, cleanupDone, gitSyncDone, initialSyncDone <-chan struct{}, mgr *jobmanager.Manager, st store.Store, jobQueue *jobqueue.Client, lg *zap.Logger) {
	stop()
	<-done
	<-retentionDone
	<-cleanupDone
	<-gitSyncDone
	<-initialSyncDone
	qctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	warnOn(logging.WithComponent(lg, logging.ComponentRiverQueue), "job queue did not drain in time", jobQueue.Stop(qctx))
	cancel()
	jobQueue.Close()
	warnOn(logging.WithComponent(lg, logging.ComponentWorkerManager), "failed to stop workers", mgr.Stop())
	warnOn(logging.WithComponent(lg, logging.ComponentDB), "failed to close store", st.Close())
}

// warnOn logs what as a warning if err is non-nil.
func warnOn(lg *zap.SugaredLogger, what string, err error) {
	if err != nil {
		lg.Warnw(what, "error", err)
	}
}

// logConfigWarnings logs each non-fatal configuration warning found while
// loading. They do not stop startup; the operator fixes the configuration.
func logConfigWarnings(lg *zap.SugaredLogger, warnings []string) {
	for _, w := range warnings {
		lg.Warnw("configuration warning", "warning", w)
	}
}
