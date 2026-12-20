// The playbook job queue uses River. PostgreSQL is the production backend;
// SQLite (experimental in River) is supported for local runs and demos. The
// scheduler enqueues one job per (project, playbook) pair; a River client in the
// master process consumes them and dispatches each run to the worker pool,
// with at most as many concurrent runs as there are worker processes.
package jobqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/utils/logging"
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

	// maxAttempts is how many times a failed run is retried before River
	// discards the job. The next scheduled run enqueues the playbook again
	// regardless, so this only bounds immediate re-runs.
	maxAttempts = 3

	// SSH failures pause scheduled runs of the same project/playbook instead of
	// retrying a host that is still unreachable. The delay doubles on each
	// consecutive failure and is capped at sshBackoffMax.
	sshBackoffBase = time.Minute
	sshBackoffMax  = 15 * time.Minute

	// staleJobAge bounds how long a queued or retryable playbook job may wait
	// before a server restart discards it. Periodic runs that piled up while
	// no server was consuming the queue would otherwise all be executed in
	// one burst.
	staleJobAge = 10 * time.Minute
)

// ErrRunInFlight is returned by EnqueueRun when a run of the same
// (project, playbook) pair is already queued, retrying, or executing: only
// one run of a pair may be in flight at a time.
var ErrRunInFlight = errors.New("riverqueue: run already in flight")

// PlaybookRunArgs is the payload of one playbook run job.
type PlaybookRunArgs struct {
	// Project is the project project name.
	Project string `json:"project"`
	// Playbook is the job name within the project (.strangsible.yml name).
	Playbook string `json:"playbook"`
	// RunID is the store run this job executes. Empty for legacy callers.
	RunID uint64 `json:"run_id,omitempty"`
	// Check requests Ansible's --check (dry-run) mode for this job.
	Check bool `json:"check,omitempty"`
}

// Kind implements river.JobArgs.
func (PlaybookRunArgs) Kind() string { return jobKind }

// PlaybookWorker works playbook run jobs.
type PlaybookWorker struct {
	river.WorkerDefaults[PlaybookRunArgs]
	// Run executes the named playbook of the named project and records its
	// result. In production it is the applier's Trigger.
	Run func(ctx context.Context, project, playbook string) error
	// RunWithID is the production variant: it receives the store run ID and
	// the check-mode flag so the applier updates the record created at
	// enqueue time and builds the right ansible-playbook arguments.
	RunWithID func(ctx context.Context, project, playbook string, runID uint64, check bool) error
}

// Work implements river.Worker.
func (w *PlaybookWorker) Work(ctx context.Context, job *river.Job[PlaybookRunArgs]) error {
	if w.RunWithID != nil {
		return w.RunWithID(ctx, job.Args.Project, job.Args.Playbook, job.Args.RunID, job.Args.Check)
	}
	if w.Run == nil {
		return fmt.Errorf("riverqueue: worker has no run function")
	}
	return w.Run(ctx, job.Args.Project, job.Args.Playbook)
}

// backend is the common surface of the PostgreSQL and SQLite River clients.
type backend interface {
	EnqueueRun(context.Context, string, string, uint64, bool) (string, error)
	CancelRun(context.Context, string) error
	CancelStale(context.Context, time.Duration) (int64, error)
	Start(context.Context) error
	Stop(context.Context) error
	Close()
}

// sshFailureState is the backoff attached to one project/playbook pair.
type sshFailureState struct {
	count int
	until time.Time
}

// Client is a handle on the River queue for playbook runs.
type Client struct {
	backend backend

	mu          sync.Mutex
	sshFailures map[string]sshFailureState
	// inFlight holds the (project, playbook) pairs with a run that is queued,
	// retrying or executing. A pair is marked when its job is inserted and
	// released when the run finishes, is canceled, or River gives up on the
	// job, so only one run of a pair may be in flight at a time.
	inFlight map[string]struct{}
	logger   *zap.SugaredLogger
}

// Open connects to the database at dsn, applies River's migrations and builds
// a client that works playbook runs with at most workers concurrent runs.
// A postgres:// DSN selects PostgreSQL; anything else selects SQLite. The
// logger is dedicated to River's own logs and may use a different level from
// strangsible's main logger.
func Open(ctx context.Context, dsn string, workers int, run func(ctx context.Context, project, playbook string, runID uint64, check bool) error, riverLogger *zap.Logger) (*Client, error) {
	// River logs through slog; the adapter writes to a zap core that already
	// carries the component field, so every River entry is tagged too.
	sugared := logging.WithComponent(riverLogger, logging.ComponentRiverQueue)
	slogLogger := slog.New(newZapSlogHandler(sugared.Desugar().Core()))

	if run == nil {
		run = func(context.Context, string, string, uint64, bool) error {
			return fmt.Errorf("riverqueue: no run function configured")
		}
	}

	var queue *Client
	runWithResult := func(ctx context.Context, project, playbook string, runID uint64, check bool) error {
		err := run(ctx, project, playbook, runID, check)
		if queue == nil {
			// Defensive: jobs only run after Start, which callers invoke
			// after Open returns, so queue is always set by then.
			return err
		}
		switch {
		case err == nil:
			queue.clearSSHBackoff(project, playbook)
			// The run finished; the pair may run again. A failed run keeps
			// its mark: River retries it with the same RunID, and the mark
			// is released by the error handler when River gives up.
			queue.releaseRun(project, playbook)
		case errors.Is(err, ansible_playbook_wrapper.ErrSSHConnection):
			queue.recordSSHFailure(project, playbook)
		}
		return err
	}

	// The error handler releases the in-flight mark when River gives up on a
	// job; it needs the client, which does not exist until after the River
	// client is built, so it is attached right below.
	handler := &sshConnectionErrorHandler{}

	riverWorkers := river.NewWorkers()
	river.AddWorker(riverWorkers, &PlaybookWorker{RunWithID: func(ctx context.Context, project, playbook string, runID uint64, check bool) error {
		ctx = ansible_playbook_wrapper.WithCheck(ansible_playbook_wrapper.WithRunID(ctx, runID), check)
		return runWithResult(ctx, project, playbook, runID, check)
	}})
	conf := &river.Config{
		JobTimeout:   jobTimeout,
		MaxAttempts:  maxAttempts,
		Queues:       map[string]river.QueueConfig{QueueName: {MaxWorkers: workers}},
		Workers:      riverWorkers,
		Logger:       slogLogger,
		ErrorHandler: handler,
	}

	if isPostgres(dsn) {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("riverqueue: connect: %w", err)
		}
		driver := riverpgxv5.New(pool)
		riverClient, err := openClient(ctx, driver, conf, slogLogger, func() { pool.Close() })
		if err != nil {
			return nil, err
		}
		queue = newClient(&pgBackend{client: riverClient, pool: pool}, sugared)
		handler.client = queue
	} else {
		db, err := sql.Open("sqlite", sqliteDriverDSN(dsn))
		if err != nil {
			return nil, fmt.Errorf("riverqueue: open sqlite: %w", err)
		}
		// SQLite allows one writer at a time; a single connection avoids most
		// SQLITE_BUSY errors. The DSN also sets a busy timeout and WAL journaling.
		db.SetMaxOpenConns(1)
		driver := riversqlite.New(db)
		riverClient, err := openClient(ctx, driver, conf, slogLogger, func() { _ = db.Close() })
		if err != nil {
			return nil, err
		}
		queue = newClient(&sqliteBackend{client: riverClient, db: db}, sugared)
		handler.client = queue
	}

	// Scheduled runs enqueued while no server was consuming the queue are not
	// useful now: they would all be executed in one burst on startup. Cancel
	// them so only the next scheduled run starts a fresh attempt.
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

// sshConnectionErrorHandler stops River from retrying a playbook that failed
// at the SSH connection: the scheduler will try again after its backoff, and
// an unreachable host (or a key awaiting approval) cannot be fixed by an
// immediate retry. It also releases the pair's in-flight mark whenever River
// gives up on a job, so a canceled or discarded run does not block the pair
// forever.
type sshConnectionErrorHandler struct {
	// client releases the in-flight marks; set by Open once the client
	// exists. Jobs only reach the error handler after the client started,
	// which happens after Open returns.
	client *Client
}

func (h *sshConnectionErrorHandler) HandleError(_ context.Context, jobRow *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	if errors.Is(err, ansible_playbook_wrapper.ErrSSHConnection) {
		// Canceled is terminal: no further attempt runs, so release now.
		h.release(jobRow)
		return &river.ErrorHandlerResult{SetCancelled: true}
	}
	if jobRow.Attempt >= jobRow.MaxAttempts {
		// River discards the job after this attempt; no retry will release
		// the mark.
		h.release(jobRow)
	}
	return nil
}

func (h *sshConnectionErrorHandler) HandlePanic(_ context.Context, jobRow *rivertype.JobRow, _ any, _ string) *river.ErrorHandlerResult {
	if jobRow.Attempt >= jobRow.MaxAttempts {
		h.release(jobRow)
	}
	return nil
}

// release drops the in-flight mark of the job's pair. It is called only when
// the job will not run again; a job that will be retried keeps its mark.
func (h *sshConnectionErrorHandler) release(jobRow *rivertype.JobRow) {
	if h.client == nil {
		return
	}
	var args PlaybookRunArgs
	if err := json.Unmarshal(jobRow.EncodedArgs, &args); err != nil {
		h.client.logger.Errorw("cannot decode job args to release an in-flight run",
			"job_id", jobRow.ID, "error", err)
		return
	}
	h.client.releaseRun(args.Project, args.Playbook)
}

func newClient(b backend, logger *zap.SugaredLogger) *Client {
	return &Client{
		backend:     b,
		sshFailures: make(map[string]sshFailureState),
		inFlight:    make(map[string]struct{}),
		logger:      logger,
	}
}

// CancelStaleRuns drops queued and retryable playbook jobs older than maxAge.
// They are runs left behind by an offline server, not work the current server
// should rush through.
func (c *Client) CancelStaleRuns(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		maxAge = staleJobAge
	}
	return c.backend.CancelStale(ctx, maxAge)
}

// ScheduledRunAllowed reports whether the scheduler may enqueue a run now.
// Manual runs bypass this check; only periodic runs observe the SSH backoff.
func (c *Client) ScheduledRunAllowed(project, playbook string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, ok := c.sshFailures[runKey(project, playbook)]
	if !ok || state.until.IsZero() {
		return true
	}
	return !time.Now().Before(state.until)
}

// recordSSHFailure grows the pause before the next scheduled attempt.
func (c *Client) recordSSHFailure(project, playbook string) {
	key := runKey(project, playbook)
	c.mu.Lock()
	state := c.sshFailures[key]
	state.count++
	delay := sshBackoffDuration(state.count)
	state.until = time.Now().Add(delay)
	c.sshFailures[key] = state
	c.mu.Unlock()

	c.logger.Warnw("ssh connection failed, pausing scheduled runs",
		"project", project, "playbook", playbook,
		"consecutive_failures", state.count, "backoff", delay.String())
}

// clearSSHBackoff resumes the normal schedule after a successful run.
func (c *Client) clearSSHBackoff(project, playbook string) {
	key := runKey(project, playbook)
	c.mu.Lock()
	_, ok := c.sshFailures[key]
	delete(c.sshFailures, key)
	c.mu.Unlock()

	if ok {
		c.logger.Infow("ssh connection recovered, resuming scheduled runs",
			"project", project, "playbook", playbook)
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
func runKey(project, playbook string) string {
	return strconv.Itoa(len(project)) + ":" + project + "/" + playbook
}

// openClient applies River's migrations and creates a client for either driver.
func openClient[TTx any](ctx context.Context, driver riverdriver.Driver[TTx], conf *river.Config, logger *slog.Logger, closeOnError func()) (*river.Client[TTx], error) {
	migrator, err := rivermigrate.New(driver, &rivermigrate.Config{Logger: logger})
	if err != nil {
		closeOnError()
		return nil, fmt.Errorf("riverqueue: new migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		closeOnError()
		return nil, fmt.Errorf("riverqueue: migrate: %w", err)
	}
	client, err := river.NewClient(driver, conf)
	if err != nil {
		closeOnError()
		return nil, fmt.Errorf("riverqueue: new client: %w", err)
	}
	return client, nil
}

func isPostgres(dsn string) bool {
	s := strings.ToLower(strings.TrimSpace(dsn))
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// sqliteDriverDSN converts the strangsible SQLite DSN forms (bare path, file: URI,
// sqlite:// or sqlite3:// URI) into a modernc.org/sqlite URL with the pragmas
// River recommends: a busy timeout, foreign keys and WAL journaling.
func sqliteDriverDSN(dsn string) string {
	s := strings.TrimSpace(dsn)
	lower := strings.ToLower(s)
	for _, prefix := range []string{"sqlite3://", "sqlite://"} {
		if strings.HasPrefix(lower, prefix) {
			s = s[len(prefix):]
			break
		}
	}
	if !strings.HasPrefix(s, "file:") {
		s = "file:" + s
	}
	const pragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"
	if strings.Contains(s, "?") {
		return s + "&" + pragmas
	}
	return s + "?" + pragmas
}

// Stale playbook jobs are periodic runs left behind by an offline server.
// Cancel them through River so state/finalized_at are updated consistently.
const (
	staleRunsQueryPostgres = `SELECT id FROM river_job
		WHERE kind = $1 AND queue = $2
		  AND state IN ('available', 'retryable')
		  AND created_at < $3
		ORDER BY id LIMIT 10000`
	staleRunsQuerySQLite = `SELECT id FROM river_job
		WHERE kind = ? AND queue = ?
		  AND state IN ('available', 'retryable')
		  AND created_at < ?
		ORDER BY id LIMIT 10000`
)

func scanStaleRunIDs(rows pgx.Rows) ([]int64, error) {
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func scanStaleRunIDsSQLite(rows *sql.Rows) ([]int64, error) {
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// cancelStaleRunIDs cancels each stale job, ignoring jobs that were finalized
// by a concurrent worker between the SELECT and the cancellation.
func cancelStaleRunIDs(ctx context.Context, ids []int64, cancel func(context.Context, int64) (*rivertype.JobRow, error)) (int64, error) {
	var canceled int64
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return canceled, err
		}
		if _, err := cancel(ctx, id); err != nil {
			if errors.Is(err, river.ErrNotFound) {
				continue
			}
			return canceled, err
		}
		canceled++
	}
	return canceled, nil
}

// pgBackend adapts River's PostgreSQL client to backend.
type pgBackend struct {
	client *river.Client[pgx.Tx]
	pool   *pgxpool.Pool
}

func (b *pgBackend) EnqueueRun(ctx context.Context, project, playbook string, runID uint64, check bool) (string, error) {
	res, err := b.client.Insert(ctx, PlaybookRunArgs{
		Project: project, Playbook: playbook, RunID: runID, Check: check,
	}, &river.InsertOpts{Queue: QueueName})
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(res.Job.ID, 10), nil
}

func (b *pgBackend) CancelRun(ctx context.Context, jobID string) error {
	id, err := strconv.ParseInt(jobID, 10, 64)
	if err != nil {
		return fmt.Errorf("riverqueue: invalid job ID %q: %w", jobID, err)
	}
	_, err = b.client.JobCancel(ctx, id)
	return err
}

func (b *pgBackend) CancelStale(ctx context.Context, maxAge time.Duration) (int64, error) {
	rows, err := b.pool.Query(ctx, staleRunsQueryPostgres,
		jobKind, QueueName, time.Now().Add(-maxAge))
	if err != nil {
		return 0, err
	}
	ids, err := scanStaleRunIDs(rows)
	if err != nil {
		return 0, err
	}
	return cancelStaleRunIDs(ctx, ids, b.client.JobCancel)
}

func (b *pgBackend) Start(ctx context.Context) error { return b.client.Start(ctx) }
func (b *pgBackend) Stop(ctx context.Context) error  { return b.client.Stop(ctx) }
func (b *pgBackend) Close()                          { b.pool.Close() }

// sqliteBackend adapts River's SQLite client to backend.
type sqliteBackend struct {
	client *river.Client[*sql.Tx]
	db     *sql.DB
}

func (b *sqliteBackend) EnqueueRun(ctx context.Context, project, playbook string, runID uint64, check bool) (string, error) {
	res, err := b.client.Insert(ctx, PlaybookRunArgs{
		Project: project, Playbook: playbook, RunID: runID, Check: check,
	}, &river.InsertOpts{Queue: QueueName})
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(res.Job.ID, 10), nil
}

func (b *sqliteBackend) CancelRun(ctx context.Context, jobID string) error {
	id, err := strconv.ParseInt(jobID, 10, 64)
	if err != nil {
		return fmt.Errorf("riverqueue: invalid job ID %q: %w", jobID, err)
	}
	_, err = b.client.JobCancel(ctx, id)
	return err
}

func (b *sqliteBackend) CancelStale(ctx context.Context, maxAge time.Duration) (int64, error) {
	rows, err := b.db.QueryContext(ctx, staleRunsQuerySQLite,
		jobKind, QueueName, time.Now().Add(-maxAge))
	if err != nil {
		return 0, err
	}
	ids, err := scanStaleRunIDsSQLite(rows)
	if err != nil {
		return 0, err
	}
	return cancelStaleRunIDs(ctx, ids, b.client.JobCancel)
}

func (b *sqliteBackend) Start(ctx context.Context) error { return b.client.Start(ctx) }
func (b *sqliteBackend) Stop(ctx context.Context) error  { return b.client.Stop(ctx) }
func (b *sqliteBackend) Close()                          { _ = b.db.Close() }

// EnqueueRun adds a job that runs the named playbook of the named project. It
// returns the River job ID, and carries runID in the payload so the worker can
// mark that run record as running.
//
// Only one run of a (project, playbook) pair may be in flight: the pair is
// marked before the job is inserted and stays marked until the run finishes,
// is canceled, or River gives up on the job. EnqueueRun reports
// ErrRunInFlight when the pair is already marked.
func (c *Client) EnqueueRun(ctx context.Context, project, playbook string, runID uint64, check bool) (string, error) {
	key := runKey(project, playbook)
	c.mu.Lock()
	if _, ok := c.inFlight[key]; ok {
		c.mu.Unlock()
		return "", fmt.Errorf("%w: %s/%s", ErrRunInFlight, project, playbook)
	}
	c.inFlight[key] = struct{}{}
	c.mu.Unlock()

	jobID, err := c.backend.EnqueueRun(ctx, project, playbook, runID, check)
	if err != nil {
		// The job never reached the queue, so the pair is not in flight.
		// While the mark was held no other enqueue could have taken it, so
		// this cannot release a mark belonging to a different job.
		c.mu.Lock()
		delete(c.inFlight, key)
		c.mu.Unlock()
		return "", err
	}
	return jobID, nil
}

// releaseRun removes the in-flight mark of a pair whose run has finished, was
// canceled, or was given up on, so the pair can run again. It logs when the
// pair was not marked, which would mean a release without a matching enqueue.
func (c *Client) releaseRun(project, playbook string) {
	key := runKey(project, playbook)
	c.mu.Lock()
	_, ok := c.inFlight[key]
	delete(c.inFlight, key)
	c.mu.Unlock()

	if !ok {
		c.logger.Errorw("releasing an unmarked in-flight run",
			"project", project, "playbook", playbook)
	}
}

// CancelRun marks a queued or running job as canceled. River cancels the
// worker's context for running jobs; the applier observes that context and
// finalizes the run record as canceled.
func (c *Client) CancelRun(ctx context.Context, jobID string) error {
	return c.backend.CancelRun(ctx, jobID)
}

// Start begins fetching and working queued playbook runs. Canceling ctx later
// does not cancel in-flight jobs; use Stop for a graceful drain.
func (c *Client) Start(ctx context.Context) error { return c.backend.Start(ctx) }

// Stop gracefully shuts the client down, waiting for in-flight runs to finish
// and be recorded, bounded by ctx.
func (c *Client) Stop(ctx context.Context) error { return c.backend.Stop(ctx) }

// Close releases the database pool.
func (c *Client) Close() { c.backend.Close() }
