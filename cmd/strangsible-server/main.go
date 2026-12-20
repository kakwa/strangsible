// Command strangsible-server runs the strangsible master process and its workers.
//
// "strangsible-server serve" runs the master process, which spawns worker child
// processes that each own one embedded Ansible interpreter and dispatch
// playbook runs to them over unix sockets (the "worker" subcommand). Local
// UI accounts are provisioned out of band with the "user" subcommand.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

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
	"github.com/kakwa/strangsible/utils/vault"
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

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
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

// workerCmd is the subcommand run for a worker child process: it serves
// the worker JSON-RPC API over a unix socket.
// It's typically run by the master process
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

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

	storeOpts := []store.OpenOption{store.WithLogger(lg), store.WithQueryLogger(dbQueryLG)}
	// Secret values and SSH private keys are always encrypted at rest; the
	// key is required in server.yml and validated at config load.
	c, cerr := cipher.NewFromBase64(conf.Server.Encryption.Key)
	if cerr != nil {
		return fail("failed to parse encryption key: %w", cerr)
	}
	storeOpts = append(storeOpts, store.WithCipher(c))
	// The database opens before the project sync: SSH git remotes read
	// their client keys and host key decisions from the stored pool, and
	// the project rows below must exist before a sync resolves them.
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	d, err = store.Open(dctx, conf.Server.Database.DSN, storeOpts...)
	cancel()
	if err != nil {
		return fail("failed to open database: %w", err)
	}

	// Git-backed projects are cloned into their configured path and pinned
	// to their tracked ref. A failure is reported, not fatal: the project
	// can be synced later through the project hook endpoint.
	projectMgr := project_manager.New(conf.Projects, apiLG.Desugar(), d)

	// project.yml is the source of truth for projects. Replace their
	// database rows first so IDs, options and the stored key pool match
	// the live configuration before the initial sync reads them.
	dctx, cancel = context.WithTimeout(ctx, 15*time.Second)
	err = d.SyncProjects(dctx, projectMgr.Projects())
	cancel()
	if err != nil {
		return fail("failed to load projects into database: %w", err)
	}

	// Spawn the worker child processes that actually run the playbooks.
	binPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	workerOpts, err := workerOptions(conf, projectMgr.Projects(), lg)
	if err != nil {
		return err
	}
	workdir, err := conf.Server.WorkdirPath(serverConfigPath)
	if err != nil {
		return fmt.Errorf("resolve workdir: %w", err)
	}
	mgr, err = jobmanager.NewManager(ctx, binPath, serverConfigPath, projectConfigPath, conf.Server.Workers, lg, append(workerOpts, jobmanager.WithWorkdir(workdir))...)
	if err != nil {
		return fmt.Errorf("failed to start workers: %w", err)
	}
	// Supervise the pool: a worker that dies or stops answering health
	// pings is restarted (with backoff) by the manager.
	mgr.Start(ctx)
	go func() {
		<-mgr.Down()
		managerLG.Errorw("a worker slot is permanently down; playbook runs will fail until the master is restarted")
	}()

	// The master keeps its own SSH multi for the host-key approval API. It
	// needs the store because trust decisions now live in the database. The
	// master never dials, hence no signer provider.
	multi, err := ssh.BuildMulti(projectMgr.Projects(), nil, d)
	if err != nil {
		return fail("failed to initialize SSH transport: %w", err)
	}
	defer multi.Close()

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
			next, err := ssh.BuildMulti(projectMgr.Projects(), nil, d)
			if err != nil {
				apiLG.Errorw("failed to rebuild SSH managers after project sync", "error", err)
				return
			}
			multi.Replace(next)
		}()
	} else {
		close(initialSyncDone)
	}

	// Playbook runs flow through a postgres-backed River queue and a River
	// client in this process dispatches them to the worker pool. The
	// scheduler below decides when each individual (project, playbook) pair
	// runs.
	jobQueue, err = jobqueue.Open(ctx, conf.Server.Database.DSN, conf.Server.Workers, func(ctx context.Context, project, playbook string, runID uint64, check bool) error {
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
		SSH:      multi,
		Enqueuer: jobQueue,
		Syncer:   syncer,
	}
	// The authenticator macro groups the login and authorization
	// dependencies. The auth sub-blocks configure role resolution and the
	// login backends: local user login is gated by auth.local.enabled (the
	// user store is always wired in, for login and role resolution), while
	// the LDAP and OAuth2 clients are only built when their blocks are
	// enabled.
	authn := &api.Authenticator{
		Users:    users,
		Tokens:   tokens,
		Sessions: sessions,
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
		l, lerr := auth.NewLDAPClient(auth.LDAPConfig{
			URL:           conf.Server.Auth.LDAP.URL,
			BaseDN:        conf.Server.Auth.LDAP.BaseDN,
			UserFilter:    conf.Server.Auth.LDAP.UserFilter,
			BindDN:        conf.Server.Auth.LDAP.BindDN,
			BindPassword:  conf.Server.Auth.LDAP.BindPassword,
			GroupBaseDN:   conf.Server.Auth.LDAP.GroupBaseDN,
			GroupUserAttr: conf.Server.Auth.LDAP.GroupUserAttr,
			SkipTLSVerify: conf.Server.Auth.LDAP.SkipTLSVerify,
			CAFile:        conf.Server.Auth.LDAP.CAFile,
		})
		if lerr != nil {
			return fail("failed to initialize LDAP client: %w", lerr)
		}
		authn.LDAP = l
	}
	if conf.Server.Auth.OAuth2.Enabled {
		o, oerr := auth.NewOAuth2Client(auth.OAuth2Config{
			ClientID:      conf.Server.Auth.OAuth2.ClientID,
			ClientSecret:  conf.Server.Auth.OAuth2.ClientSecret,
			AuthURL:       conf.Server.Auth.OAuth2.AuthURL,
			TokenURL:      conf.Server.Auth.OAuth2.TokenURL,
			UserInfoURL:   conf.Server.Auth.OAuth2.UserInfoURL,
			Scopes:        conf.Server.Auth.OAuth2.Scopes,
			RedirectURL:   conf.Server.Auth.OAuth2.RedirectURL,
			UsernameClaim: conf.Server.Auth.OAuth2.UsernameClaim,
			GroupsClaim:   conf.Server.Auth.OAuth2.GroupsClaim,
			SkipTLSVerify: conf.Server.Auth.OAuth2.SkipTLSVerify,
			CAFile:        conf.Server.Auth.OAuth2.CAFile,
		})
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
	rotationDone := housekeeping.Start(ctx,
		housekeeping.NewRotation(st, dbLG.Desugar()))
	// Git-backed projects with a git.sync_interval pull their repository on
	// that interval; a changed checkout refreshes the database rows and the
	// applier's project view so playbooks match the fresh checkout.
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
	if err := srv.ListenAndServe(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		apiLG.Errorw("server failed", "error", err)
		shutdown(stop, done, retentionDone, cleanupDone, rotationDone, gitSyncDone, initialSyncDone, mgr, st, jobQueue, lg)
		return err
	}
	shutdown(stop, done, retentionDone, cleanupDone, rotationDone, gitSyncDone, initialSyncDone, mgr, st, jobQueue, lg)
	apiLG.Infow("strangsible stopped")
	return nil
}

// workerOptions builds the manager options: workers are always pinned to
// projects, and when sandboxing is enabled a Landlock manifest is applied
// to each worker process.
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

// scheduleCallbacks returns the job provider and callback for the scheduler.
// The provider reads the live project list on every reconcile: git-backed
// projects gain (or change) their playbooks and schedules only after a sync.
// serverJitter is server.yml's schedule_jitter window, the last level of the
// playbook → project → server jitter inheritance.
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
		record := store.RunRecord{Project: project, Playbook: playbook, State: store.RunStateQueued}
		// Link the run to its project row so deleting the project
		// removes the run history. A missing row falls back to CreateRun.
		if id, err := st.ProjectID(ctx, project); err == nil {
			record.ProjectID = &id
		}
		if err := st.CreateRun(ctx, &record); err != nil {
			return err
		}
		jobID, err := jobQueue.EnqueueRun(ctx, project, playbook, record.ID, false)
		if err != nil {
			if errors.Is(err, jobqueue.ErrRunInFlight) {
				// A manual run (or an earlier tick's run) is still in
				// flight for this pair; skip this one. Drop the record
				// reserved for the rejected job so it does not linger as
				// queued forever: retention pruning keeps queued runs.
				if delErr := st.DeleteRun(ctx, record.ID); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
					logging.WithComponent(lg, logging.ComponentDB).Warnw(
						"failed to drop run record of a rejected scheduled run",
						"run", record.ID, "error", delErr)
				}
				logging.WithComponent(lg, logging.ComponentRiverQueue).Debugw(
					"skipping scheduled run, one is already in flight",
					"project", project, "playbook", playbook)
				return nil
			}
			return err
		}
		record.JobID = jobID
		if err := st.UpdateRun(ctx, record); err != nil {
			logging.WithComponent(lg, logging.ComponentDB).Warnw(
				"failed to store job ID for scheduled run", "run", record.ID, "error", err)
		}
		return nil
	}
	return provider, runScheduled
}

// jobJitter resolves the effective jitter window of one job: the playbook's
// own window, else the project's, else the server default. A nil pointer
// means "inherit" at that level; the server default is never nil once the
// configuration has been validated.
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

	// A sandboxed worker is pinned to one project. Read and apply its
	// manifest before any SSH manager or embedded interpreter is created,
	// so no sibling project's credentials enter this process.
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

	// Every component created inside this process inherits the worker id and
	// pid, so their entries can be matched with the manager's logs even as
	// the slot's process is restarted.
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

	// The worker shares the master's checkouts: resolve the playbooks of
	// git-backed projects from disk so its SSH managers match what the
	// master will dispatch. Reload does not touch git.
	// Workers never sync git, so they need no key store; SSH repos built
	// here fail with a clear error if anything ever tries to sync them.
	projectMgr := project_manager.New(conf.Projects, workerBase, nil)
	if err := projectMgr.Reload(); err != nil {
		workerLG.Warnw("failed to resolve projects at startup; will retry when a run needs them", "error", err)
	}

	// The worker's managers consult the project's stored private keys on
	// every dial, so the store is opened before the transport is built. The
	// project rows themselves are resolved lazily per dial: the master's
	// startup sync can still be in flight when this process opens.
	keyOpts := []store.OpenOption{store.WithLogger(workerBase), store.WithQueryLogger(workerQueryLG)}
	// The worker reads the same rows as the master, so it needs the same
	// cipher; the key is required in server.yml and validated at config
	// load.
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

	// Vault-type secrets are resolved from the configured Vault KV store at
	// run time. The client is nil when the server has no vault block, in
	// which case a vault-type secret is a run error.
	var vaultClient *vault.Client
	if conf.Server.Vault.Enabled() {
		vaultClient, err = vault.New(conf.Server.Vault)
		if err != nil {
			return fmt.Errorf("failed to initialize Vault client: %w", err)
		}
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

	// refresh re-resolves the projects and swaps in SSH managers for
	// playbooks that appeared after startup (e.g. a .strangsible.yml that a
	// git sync brought into the checkout while this process was coming
	// up). It is called on demand when a run arrives for an unknown scope,
	// so the worker heals itself instead of failing until the next restart.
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

	// The worker's runtime files (embedded plugins, SSH bridge lock) go to
	// its per-project runtime directory when the master assigned one
	// (always, for pinned workers); the directory is inside the worker's
	// Landlock write set when sandboxed. Without an assignment they fall
	// back to its private scratch directory when sandboxed, otherwise to
	// the configured workdir.
	workdir, err := conf.Server.WorkdirPath(serverConfigPath)
	if err != nil {
		return fmt.Errorf("resolve workdir: %w", err)
	}
	switch {
	case runtimeDir != "":
		workdir = runtimeDir
	case sandboxManifestPath != "":
		if tmp := os.Getenv("TMPDIR"); tmp != "" {
			workdir = tmp
		}
	}
	runner, err := ansible_playbook_wrapper.NewRunner(multi, workdir)
	if err != nil {
		return fmt.Errorf("failed to initialize embedded Python: %w", err)
	}
	defer runner.Close()

	// The worker resolves the values of a run's declared secrets from the
	// store at run time (only the names cross the wire) and writes the
	// per-run secrets file to its private workdir. Vault-type secrets are
	// resolved from the configured Vault KV store at their path; the client
	// is nil when the server has no vault block.
	secretProvider := jobworker.NewStoredSecretProvider(keyStore, vaultClient)
	// The store resolves the stored facts of every project host for runs
	// that opt into external facts (only the flag crosses the wire; the
	// facts themselves stay in this process).
	srv := jobworker.NewRPCServer(jobworker.NewServer(runner, multi, secretProvider, workdir, workerBase).WithExternalFacts(keyStore).WithRefresh(refresh))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	workerLG.Infow("starting worker", "socket", socketPath)
	return jobworker.Serve(ctx, socketPath, srv, workerBase, 10*time.Second)
}

// shutdown stops the scheduler and the background passes (including the
// periodic git pulls), drains the job queue (waiting for in-flight playbook
// runs to finish and be recorded), then terminates the workers and closes
// the store in that order: in-progress runs may still be writing to the
// store while they finish, and they run inside the worker processes.
func shutdown(stop context.CancelFunc, done, retentionDone, cleanupDone, rotationDone, gitSyncDone, initialSyncDone <-chan struct{}, mgr *jobmanager.Manager, st store.Store, jobQueue *jobqueue.Client, lg *zap.Logger) {
	stop()
	<-done
	<-retentionDone
	<-cleanupDone
	<-rotationDone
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
