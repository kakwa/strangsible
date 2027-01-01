// The playbook job queue uses River: PostgreSQL in production, SQLite (experimental) for local runs and demos. The
// scheduler registers River periodic jobs per (project, playbook) pair; the leader enqueues ticks and any server's
// workers execute them.
package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/utils/logging"
	"github.com/kakwa/strangsible/utils/sqlitedsn"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"go.uber.org/zap"

	// Registers the "sqlite" database/sql driver used by riversqlite.
	_ "modernc.org/sqlite"
)

const (
	// QueueName is the name of the queue playbook runs are worked from.
	QueueName = "playbooks"

	// jobKind identifies playbook run jobs in the river_job table.
	jobKind = "playbook_run"

	// jobTimeout bounds one playbook run; a run that outlives it is canceled
	// and its result is still recorded by the applier.
	jobTimeout = 30 * time.Minute

	// maxAttempts bounds how many times a failed run is retried before River discards the job; the next scheduled run
	// enqueues the playbook again regardless, so this only bounds immediate re-runs.
	maxAttempts = 3

	// SSH failures pause scheduled runs of the same pair instead of retrying an unreachable host; the delay doubles on
	// each consecutive failure and is capped at sshBackoffMax.
	sshBackoffBase = time.Minute
	sshBackoffMax  = 15 * time.Minute

	// backoffTimeout bounds DB reads/writes for SSH backoff state.
	backoffTimeout = 5 * time.Second

	// staleJobAge bounds how long a queued or retryable job may wait before a server restart discards it: periodic runs
	// piled up while no server consumed the queue would otherwise all run in one burst.
	staleJobAge = 10 * time.Minute
)

// ErrRunInFlight is returned by EnqueueRun when a run of the same (project, playbook) pair is already queued, retrying
// or executing: only one run of a pair may be in flight at a time.
var ErrRunInFlight = errors.New("riverqueue: run already in flight")

// inFlightUniqueOpts enforces at most one active (non-terminal) job per (project, playbook) pair in the database across
// all servers. Completed, cancelled and discarded states are omitted so the pair becomes enqueueable again as soon as a
// run finishes or River gives up.
var inFlightUniqueOpts = river.UniqueOpts{
	ByArgs:  true,
	ByQueue: true,
	ByState: []rivertype.JobState{
		rivertype.JobStateAvailable,
		rivertype.JobStatePending,
		rivertype.JobStateRunning,
		rivertype.JobStateRetryable,
		rivertype.JobStateScheduled,
	},
}

func playbookInsertOpts() *river.InsertOpts {
	return &river.InsertOpts{
		Queue:      QueueName,
		UniqueOpts: inFlightUniqueOpts,
	}
}

// PlaybookRunArgs is the payload of one playbook run job. Project and Playbook
// carry river:"unique" so River deduplicates active jobs per pair regardless of
// RunID or Check.
type PlaybookRunArgs struct {
	// Project is the project name.
	Project string `json:"project" river:"unique"`
	// Playbook is the job name within the project (.strangsible.yml name).
	Playbook string `json:"playbook" river:"unique"`
	// RunID is the store run this job executes. Empty for scheduled runs,
	// where the applier creates the run record as it starts.
	RunID uuid.UUID `json:"run_id,omitempty"`
	// Check requests Ansible's --check (dry-run) mode for this job.
	Check bool `json:"check,omitempty"`
}

// Kind implements river.JobArgs.
func (PlaybookRunArgs) Kind() string { return jobKind }

// PlaybookWorker works playbook run jobs.
type PlaybookWorker struct {
	river.WorkerDefaults[PlaybookRunArgs]
	// RunWithID executes the named playbook and records its result; it receives the store run ID and check-mode flag so
	// the applier updates the record created at enqueue time.
	RunWithID func(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) error
}

// Work implements river.Worker.
func (w *PlaybookWorker) Work(ctx context.Context, job *river.Job[PlaybookRunArgs]) error {
	if w.RunWithID == nil {
		return fmt.Errorf("riverqueue: worker has no run function")
	}
	if job.JobRow != nil && job.ID > 0 {
		ctx = playbook.WithJobID(ctx, strconv.FormatInt(job.ID, 10))
	}
	return w.RunWithID(ctx, job.Args.Project, job.Args.Playbook, job.Args.RunID, job.Args.Check)
}

// BackoffStore persists per-(project, playbook) SSH failure backoff state so
// all servers sharing a database observe the same scheduled-run pause.
type BackoffStore interface {
	// Allowed reports whether scheduled runs for (project, playbook) may proceed at now.
	Allowed(ctx context.Context, project, playbook string, now time.Time) (bool, error)
	// RecordFailure increments the failure count and schedules the next allowed
	// time using delay(failures). Returns the updated failure count and delay.
	RecordFailure(ctx context.Context, project, playbook string, now time.Time, delay func(failures int) time.Duration) (int, time.Duration, error)
	// Clear removes any active backoff for (project, playbook), reporting whether one existed.
	Clear(ctx context.Context, project, playbook string) (bool, error)
}

// OpenOption customizes Open.
type OpenOption func(*openConfig)

type openConfig struct {
	backoff    BackoffStore
	jobTimeout time.Duration
	testOnly   bool
}

// WithBackoffStore persists SSH failure backoff state in store instead of
// process memory so multiple servers share backoff decisions.
func WithBackoffStore(store BackoffStore) OpenOption {
	return func(c *openConfig) { c.backoff = store }
}

// WithJobTimeout overrides the default per-run job timeout.
func WithJobTimeout(timeout time.Duration) OpenOption {
	return func(c *openConfig) { c.jobTimeout = timeout }
}

// withTestOnly configures River's TestOnly mode so unit tests do not wait for
// maintenance startup stagger.
func withTestOnly() OpenOption {
	return func(c *openConfig) { c.testOnly = true }
}

// backend is the common surface of the PostgreSQL and SQLite River clients.
type backend interface {
	EnqueueRun(context.Context, string, string, uuid.UUID, bool) (string, error)
	CancelJob(context.Context, int64) error
	CancelStale(context.Context, time.Duration) (int64, error)
	AddPeriodicJob(*river.PeriodicJob) (rivertype.PeriodicJobHandle, error)
	RemovePeriodicJob(rivertype.PeriodicJobHandle)
	Start(context.Context) error
	Stop(context.Context) error
	Close()
}

// sshFailureState is the in-memory backoff attached to one project/playbook pair
// when no persistent BackoffStore is configured.
type sshFailureState struct {
	count int
	until time.Time
}

type memoryBackoffStore struct {
	mu     sync.Mutex
	states map[string]sshFailureState
}

func newMemoryBackoffStore() *memoryBackoffStore {
	return &memoryBackoffStore{states: make(map[string]sshFailureState)}
}

func (m *memoryBackoffStore) Allowed(_ context.Context, project, pb string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.states[runKey(project, pb)]
	if !ok || state.until.IsZero() {
		return true, nil
	}
	return !now.Before(state.until), nil
}

func (m *memoryBackoffStore) RecordFailure(_ context.Context, project, pb string, now time.Time, delayFn func(int) time.Duration) (int, time.Duration, error) {
	key := runKey(project, pb)
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.states[key]
	state.count++
	delay := delayFn(state.count)
	state.until = now.Add(delay)
	m.states[key] = state
	return state.count, delay, nil
}

func (m *memoryBackoffStore) Clear(_ context.Context, project, pb string) (bool, error) {
	key := runKey(project, pb)
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.states[key]
	delete(m.states, key)
	return ok, nil
}

// Client is a handle on the River queue for playbook runs.
type Client struct {
	backend backend
	backoff BackoffStore
	logger  *zap.SugaredLogger
}

// Open connects at dsn (postgres:// selects PostgreSQL, anything else SQLite), applies River's migrations and builds a
// client running at most workers concurrent runs; logger is dedicated to River's own logs.
func Open(ctx context.Context, dsn string, workers int, run func(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) error, riverLogger *zap.Logger, opts ...OpenOption) (*Client, error) {
	var ocfg openConfig
	for _, opt := range opts {
		opt(&ocfg)
	}

	// River logs through slog; the adapter writes to a zap core that already
	// carries the component field, so every River entry is tagged too.
	sugared := logging.WithComponent(riverLogger, logging.ComponentRiverQueue)
	slogLogger := slog.New(newZapSlogHandler(sugared.Desugar().Core()))

	if run == nil {
		run = func(context.Context, string, string, uuid.UUID, bool) error {
			return fmt.Errorf("riverqueue: no run function configured")
		}
	}

	var queue *Client
	runWithResult := func(ctx context.Context, project, pb string, runID uuid.UUID, check bool) error {
		err := run(ctx, project, pb, runID, check)
		if queue == nil {
			// Defensive: jobs only run after Start, which callers invoke
			// after Open returns, so queue is always set by then.
			return err
		}
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backoffTimeout)
		defer cancel()
		switch {
		case err == nil:
			queue.clearSSHBackoff(bctx, project, pb)
		case errors.Is(err, playbook.ErrSSHConnection):
			queue.recordSSHFailure(bctx, project, pb)
		}
		return err
	}

	riverWorkers := river.NewWorkers()
	river.AddWorker(riverWorkers, &PlaybookWorker{RunWithID: func(ctx context.Context, project, pb string, runID uuid.UUID, check bool) error {
		ctx = playbook.WithCheck(playbook.WithRunID(ctx, runID), check)
		return runWithResult(ctx, project, pb, runID, check)
	}})
	timeout := jobTimeout
	if ocfg.jobTimeout > 0 {
		timeout = ocfg.jobTimeout
	}
	conf := &river.Config{
		JobTimeout:   timeout,
		MaxAttempts:  maxAttempts,
		Queues:       map[string]river.QueueConfig{QueueName: {MaxWorkers: workers}},
		Workers:      riverWorkers,
		Logger:       slogLogger,
		ErrorHandler: &sshConnectionErrorHandler{},
		TestOnly:     ocfg.testOnly,
	}

	var b backend
	if isPostgres(dsn) {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("riverqueue: connect: %w", err)
		}
		b, err = openBackend(ctx, riverpgxv5.New(pool), conf, slogLogger, pool.Close)
		if err != nil {
			return nil, err
		}
	} else {
		db, err := sql.Open("sqlite", sqlitedsn.DSN(dsn))
		if err != nil {
			return nil, fmt.Errorf("riverqueue: open sqlite: %w", err)
		}
		// SQLite allows one writer at a time; a single connection avoids most
		// SQLITE_BUSY errors. The DSN also sets a busy timeout and WAL journaling.
		db.SetMaxOpenConns(1)
		b, err = openBackend(ctx, riversqlite.New(db), conf, slogLogger, func() { _ = db.Close() })
		if err != nil {
			return nil, err
		}
	}
	queue = newClient(b, ocfg.backoff, sugared)

	// Scheduled runs enqueued while no server consumed the queue would all execute in one burst on startup; cancel them
	// so only the next scheduled run starts a fresh attempt.
	cancelled, err := queue.CancelStaleRuns(ctx, staleJobAge)
	if err != nil {
		queue.Close()
		return nil, fmt.Errorf("riverqueue: cancel stale runs: %w", err)
	}
	if cancelled > 0 {
		sugared.Infow("cancelled stale queued playbook runs",
			"count", cancelled, "older_than", staleJobAge.String())
	}
	return queue, nil
}

// sshConnectionErrorHandler stops River from retrying a playbook that failed at
// the SSH connection (the scheduler retries after its backoff) or exceeded its
// job timeout.
type sshConnectionErrorHandler struct{}

func (*sshConnectionErrorHandler) HandleError(_ context.Context, _ *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	if errors.Is(err, playbook.ErrSSHConnection) || errors.Is(err, context.DeadlineExceeded) {
		return &river.ErrorHandlerResult{SetCancelled: true}
	}
	return nil
}

func (*sshConnectionErrorHandler) HandlePanic(_ context.Context, _ *rivertype.JobRow, _ any, _ string) *river.ErrorHandlerResult {
	return nil
}

func newClient(b backend, backoff BackoffStore, logger *zap.SugaredLogger) *Client {
	if backoff == nil {
		backoff = newMemoryBackoffStore()
	}
	return &Client{
		backend: b,
		backoff: backoff,
		logger:  logger,
	}
}

// CancelStaleRuns drops queued and retryable jobs older than maxAge: they are runs left behind by an offline server,
// not work the current server should rush through.
func (c *Client) CancelStaleRuns(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		maxAge = staleJobAge
	}
	return c.backend.CancelStale(ctx, maxAge)
}

// ScheduledRunAllowed reports whether the scheduler may enqueue a run now.
// Manual runs bypass this check; only periodic runs observe the SSH backoff.
func (c *Client) ScheduledRunAllowed(ctx context.Context, project, pb string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	allowed, err := c.backoff.Allowed(ctx, project, pb, time.Now())
	if err != nil {
		c.logger.Warnw("failed to check ssh backoff, allowing scheduled run",
			"project", project, "playbook", pb, "error", err)
		return true
	}
	return allowed
}

// recordSSHFailure grows the pause before the next scheduled attempt.
func (c *Client) recordSSHFailure(ctx context.Context, project, pb string) {
	count, delay, err := c.backoff.RecordFailure(ctx, project, pb, time.Now(), sshBackoffDuration)
	if err != nil {
		c.logger.Warnw("failed to record ssh backoff",
			"project", project, "playbook", pb, "error", err)
		return
	}
	c.logger.Warnw("ssh connection failed, pausing scheduled runs",
		"project", project, "playbook", pb,
		"consecutive_failures", count, "backoff", delay.String())
}

// clearSSHBackoff resumes the normal schedule after a successful run.
func (c *Client) clearSSHBackoff(ctx context.Context, project, pb string) {
	cleared, err := c.backoff.Clear(ctx, project, pb)
	if err != nil {
		c.logger.Warnw("failed to clear ssh backoff",
			"project", project, "playbook", pb, "error", err)
		return
	}
	if cleared {
		c.logger.Infow("ssh connection recovered, resuming scheduled runs",
			"project", project, "playbook", pb)
	}
}

func sshBackoffDuration(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	delay := sshBackoffBase
	for i := 1; i < failures && delay < sshBackoffMax; i++ {
		delay *= 2
	}
	if delay > sshBackoffMax {
		delay = sshBackoffMax
	}
	return delay
}

// runKey length-prefixes the project so a project name containing '/' cannot
// collide with a different project/playbook pair.
func runKey(project, pb string) string {
	return strconv.Itoa(len(project)) + ":" + project + "/" + pb
}

// openBackend applies River's migrations and wraps the driver client in a backend.
func openBackend[TTx any](ctx context.Context, driver riverdriver.Driver[TTx], conf *river.Config, logger *slog.Logger, closePool func()) (backend, error) {
	migrator, err := rivermigrate.New(driver, &rivermigrate.Config{Logger: logger})
	if err != nil {
		closePool()
		return nil, fmt.Errorf("riverqueue: new migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		closePool()
		return nil, fmt.Errorf("riverqueue: migrate: %w", err)
	}
	client, err := river.NewClient(driver, conf)
	if err != nil {
		closePool()
		return nil, fmt.Errorf("riverqueue: new client: %w", err)
	}
	return &riverBackend[TTx]{client: client, close: closePool}, nil
}

func isPostgres(dsn string) bool {
	s := strings.ToLower(strings.TrimSpace(dsn))
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// riverBackend adapts a generic River client to backend.
type riverBackend[TTx any] struct {
	client *river.Client[TTx]
	close  func()
}

func (b *riverBackend[TTx]) EnqueueRun(ctx context.Context, project, pb string, runID uuid.UUID, check bool) (string, error) {
	res, err := b.client.Insert(ctx, PlaybookRunArgs{
		Project: project, Playbook: pb, RunID: runID, Check: check,
	}, playbookInsertOpts())
	if err != nil {
		return "", err
	}
	if res.UniqueSkippedAsDuplicate {
		return "", fmt.Errorf("%w: %s/%s", ErrRunInFlight, project, pb)
	}
	return strconv.FormatInt(res.Job.ID, 10), nil
}

func (b *riverBackend[TTx]) CancelJob(ctx context.Context, jobID int64) error {
	_, err := b.client.JobCancel(ctx, jobID)
	if errors.Is(err, river.ErrNotFound) {
		return nil
	}
	return err
}

// CancelStale cancels available/retryable playbook jobs older than maxAge.
func (b *riverBackend[TTx]) CancelStale(ctx context.Context, maxAge time.Duration) (int64, error) {
	cutoff := time.Now().Add(-maxAge)
	params := river.NewJobListParams().
		Kinds(jobKind).Queues(QueueName).
		States(rivertype.JobStateAvailable, rivertype.JobStateRetryable).
		First(1000)
	var canceled int64
	for {
		res, err := b.client.JobList(ctx, params)
		if err != nil {
			return canceled, err
		}
		for _, job := range res.Jobs {
			if !job.CreatedAt.Before(cutoff) {
				continue
			}
			if _, err := b.client.JobCancel(ctx, job.ID); err != nil {
				if errors.Is(err, river.ErrNotFound) {
					continue
				}
				return canceled, err
			}
			canceled++
		}
		if res.LastCursor == nil || len(res.Jobs) == 0 {
			return canceled, nil
		}
		params = params.After(res.LastCursor)
	}
}

func (b *riverBackend[TTx]) AddPeriodicJob(job *river.PeriodicJob) (rivertype.PeriodicJobHandle, error) {
	return b.client.PeriodicJobs().AddSafely(job)
}

func (b *riverBackend[TTx]) RemovePeriodicJob(handle rivertype.PeriodicJobHandle) {
	b.client.PeriodicJobs().Remove(handle)
}

func (b *riverBackend[TTx]) Start(ctx context.Context) error { return b.client.Start(ctx) }
func (b *riverBackend[TTx]) Stop(ctx context.Context) error  { return b.client.Stop(ctx) }
func (b *riverBackend[TTx]) Close()                          { b.close() }

// EnqueueRun adds a job running the named playbook, carrying runID so the worker can mark the run record. River's
// database unique constraint guarantees at most one active job per (project, playbook) pair across all servers.
func (c *Client) EnqueueRun(ctx context.Context, project, pb string, runID uuid.UUID, check bool) (string, error) {
	return c.backend.EnqueueRun(ctx, project, pb, runID, check)
}

// CancelRun cancels a queued or running River job by its string job ID.
func (c *Client) CancelRun(ctx context.Context, jobID string) error {
	id, err := strconv.ParseInt(strings.TrimSpace(jobID), 10, 64)
	if err != nil {
		return fmt.Errorf("riverqueue: invalid job ID %q: %w", jobID, err)
	}
	return c.backend.CancelJob(ctx, id)
}

// AddPeriodicJob registers a periodic job on River's leader-elected scheduler.
func (c *Client) AddPeriodicJob(job *river.PeriodicJob) (rivertype.PeriodicJobHandle, error) {
	return c.backend.AddPeriodicJob(job)
}

// RemovePeriodicJob unregisters a previously added periodic job.
func (c *Client) RemovePeriodicJob(handle rivertype.PeriodicJobHandle) {
	c.backend.RemovePeriodicJob(handle)
}

// Start begins fetching and working queued playbook runs. Canceling ctx later
// does not cancel in-flight jobs; use Stop for a graceful drain.
func (c *Client) Start(ctx context.Context) error { return c.backend.Start(ctx) }

// Stop gracefully shuts the client down, waiting for in-flight runs to finish
// and be recorded, bounded by ctx.
func (c *Client) Stop(ctx context.Context) error { return c.backend.Stop(ctx) }

// Close releases the database pool.
func (c *Client) Close() { c.backend.Close() }
