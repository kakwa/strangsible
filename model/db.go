// Package store implements the Store interface on PostgreSQL or SQLite via
// gorm. The flavor is selected from the DSN at Open time (see dialectorFor),
// so a single build serves either backend.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kakwa/strangsible/utils/cipher"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// DB is a Store backed by PostgreSQL or SQLite.
type DB struct {
	gdb    *gorm.DB
	logger *zap.SugaredLogger
	cipher *cipher.Cipher
}

// OpenOption customizes the database handle.
type OpenOption func(*openConfig)

type openConfig struct {
	logger      *zap.Logger
	queryLogger *zap.Logger
	cipher      *cipher.Cipher
}

// WithLogger makes the store emit component-tagged structured logs through the
// given logger. The default is a no-op logger.
func WithLogger(logger *zap.Logger) OpenOption {
	return func(c *openConfig) { c.logger = logger }
}

// WithQueryLogger makes the store route gorm's SQL statements and errors
// through the given logger, at a level that is independent of the store's own
// component logs. The default is a silent gorm logger.
func WithQueryLogger(logger *zap.Logger) OpenOption {
	return func(c *openConfig) { c.queryLogger = logger }
}

// WithCipher enables symmetric at-rest encryption for secret values and SSH
// private keys stored by the handle. Values written through the store are
// encrypted; reads decrypt them. Values written before encryption was
// enabled (no "strangsible:" prefix) are still readable. The default is no
// encryption.
func WithCipher(c *cipher.Cipher) OpenOption {
	return func(cfg *openConfig) { cfg.cipher = c }
}

// queryLoggerFor returns the gorm logger to install: a zap-backed logger when
// a query logger was configured, otherwise gorm's silent default so stores
// opened without one (tests, the CLI) log nothing.
func queryLoggerFor(conf openConfig) gormlogger.Interface {
	if conf.queryLogger == nil {
		return gormlogger.Default.LogMode(gormlogger.Silent)
	}
	return logging.NewGormLogger(conf.queryLogger)
}

// Connection retry tuning for Open. A transient database outage (for example
// the server is restarting while workers are starting) is retried with a
// growing pause between attempts instead of failing immediately. The context
// bounds the total retry time.
const (
	connectTimeout     = 5 * time.Second
	connectBackoff     = 100 * time.Millisecond
	connectBackoffMax  = 30 * time.Second
	connectMaxAttempts = 10
)

// Open connects to the database described by dsn and migrates the schema.
// The backend is chosen from the DSN: a postgres:// (or postgresql://) URI
// opens PostgreSQL, anything else (a file path, a file: URI, or a
// sqlite:// URI) opens SQLite.
func Open(ctx context.Context, dsn string, opts ...OpenOption) (*DB, error) {
	conf := openConfig{}
	for _, opt := range opts {
		opt(&conf)
	}
	lg := logging.WithComponent(conf.logger, logging.ComponentDB)

	d, err := dialectorFor(dsn)
	if err != nil {
		return nil, fmt.Errorf("resolve database dialect: %w", err)
	}
	// The gorm SQL logger is fixed for the lifetime of the handle: it
	// reflects the separately configured database_logs level, or stays silent
	// when no query logger was provided.
	gl := queryLoggerFor(conf)

	// Open with backoff: a transient database outage must not immediately
	// fail startup. Each attempt opens a fresh pool and pings it; on failure
	// the pool is closed and the next attempt waits longer before retrying.
	// The context bounds the total time spent retrying.
	var gdb *gorm.DB
	var lastErr error
	backoff := connectBackoff
	for attempt := 1; attempt <= connectMaxAttempts; attempt++ {
		if attempt > 1 {
			lg.Warnw("database connection failed, retrying",
				"attempt", attempt-1, "error", lastErr, "backoff", backoff)
			if !sleepFor(ctx, backoff) {
				return nil, fmt.Errorf("connect database: %w", lastErr)
			}
			backoff *= 2
			if backoff > connectBackoffMax {
				backoff = connectBackoffMax
			}
		}
		gdb, err = openOnce(ctx, d, gl)
		if err == nil {
			break
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}

	// Users, projects and context-scoped hosts are migrated with their
	// associations. Runs, per-host recaps, task history, secrets and the
	// SSH tables all carry foreign keys to projects, hosts or runs, so
	// deleting a project removes its key material, stored secrets, host-key
	// trust decisions and run history with it.
	if err := gdb.WithContext(ctx).AutoMigrate(
		&UserRecord{}, &Project{}, &Host{},
		&RunRecord{}, &HostRun{}, &TaskState{}, &TaskRunResult{}, &TokenRecord{}, &SessionRecord{},
		&SSHKeyRecord{}, &HostKeyRecord{}, &SecretRecord{}, &SecretVersionIndex{}, &VersionRecord{},
	); err != nil {
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	// Record the schema version this build applied, so the database keeps an
	// audit trail of which releases migrated it (see VersionRecord).
	if err := recordSchemaVersion(gdb.WithContext(ctx), lg); err != nil {
		return nil, fmt.Errorf("record schema version: %w", err)
	}
	lg.Infow("database opened", "backend", d.name, "encrypted", conf.cipher != nil)
	return &DB{gdb: gdb, logger: lg, cipher: conf.cipher}, nil
}

// openOnce makes a single attempt to open the database and ping it. On failure
// any resources acquired by the attempt are released so the next attempt
// starts from a clean state. gl is the gorm SQL logger to install on the
// handle.
func openOnce(ctx context.Context, d dialect, gl gormlogger.Interface) (*gorm.DB, error) {
	gdb, err := gorm.Open(d.open, &gorm.Config{
		Logger:         gl,
		TranslateError: true,
	})
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("acquire sql.DB: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return gdb, nil
}

// sleepFor pauses for d, returning false if ctx is done first.
func sleepFor(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// runIDCounter allocates run IDs before the database assigns them. Runs are
// created before their queue job is inserted, so the ID must come from here.
var runIDCounter atomic.Uint64

func init() {
	runIDCounter.Store(uint64(time.Now().UnixNano()))
}

func (d *DB) CreateRun(ctx context.Context, in *RunRecord) error {
	if in.ID == 0 {
		in.ID = runIDCounter.Add(1)
	}
	if in.StartedAt.IsZero() {
		in.StartedAt = time.Now().UTC()
	}
	if in.State == "" {
		in.State = RunStateQueued
	}
	// The foreign key to projects requires a project row before the run
	// can be inserted; create the placeholder when the startup sync has not
	// run yet (tests, ad-hoc projects).
	if in.ProjectID == nil {
		id, err := ensureProject(d.gdb.WithContext(ctx), in.Project)
		if err != nil {
			return err
		}
		in.ProjectID = &id
	}
	if err := d.gdb.WithContext(ctx).Create(in).Error; err != nil {
		return fmt.Errorf("insert run: %w", err)
	}
	return nil
}

// runUpdates lists every mutable run column. The map form updates zero
// values too, which is what finalizing a run needs.
func runUpdates(r RunRecord) map[string]any {
	return map[string]any{
		"project": r.Project, "playbook": r.Playbook, "started_at": r.StartedAt,
		"finished_at": r.FinishedAt, "duration_ms": r.DurationMS, "exit_code": r.ExitCode,
		"success": r.Success, "hosts": r.Hosts, "changed_hosts": r.ChangedHosts,
		"failed_hosts": r.FailedHosts, "unreachable_hosts": r.UnreachableHosts,
		"state":    r.State,
		"canceled": r.Canceled, "check": r.Check, "comment": r.Comment,
		"host_limit": r.Limit, "job_id": r.JobID, "inventory": r.Inventory,
		"error_message": r.ErrorMessage,
	}
}

func (d *DB) UpdateRun(ctx context.Context, in RunRecord) error {
	res := d.gdb.WithContext(ctx).Model(&RunRecord{}).Where("id = ?", in.ID).Updates(runUpdates(in))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) DeleteRun(ctx context.Context, id uint64) error {
	tx := d.gdb.WithContext(ctx).Begin()
	if tx.Error != nil {
		return tx.Error
	}
	rollback := func(err error) error {
		tx.Rollback()
		return err
	}
	// The foreign keys cascade on PostgreSQL, but SQLite does not enforce
	// them, so the child rows are removed explicitly, as PruneRuns does.
	// Task-state rows survive the run and keep the latest state: clear their
	// link to this run instead of deleting them (the foreign key is ON DELETE
	// SET NULL).
	if err := tx.Model(&TaskState{}).Where("last_run_id = ?", id).
		Update("last_run_id", nil).Error; err != nil {
		return rollback(fmt.Errorf("clear task state run links: %w", err))
	}
	if err := tx.Where("run_id = ?", id).Delete(&HostRun{}).Error; err != nil {
		return rollback(fmt.Errorf("delete host run history: %w", err))
	}
	if err := tx.Where("run_id = ?", id).Delete(&TaskRunResult{}).Error; err != nil {
		return rollback(fmt.Errorf("delete task results: %w", err))
	}
	res := tx.Where("id = ?", id).Delete(&RunRecord{})
	if res.Error != nil {
		return rollback(fmt.Errorf("delete run: %w", res.Error))
	}
	if res.RowsAffected == 0 {
		return rollback(ErrNotFound)
	}
	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("commit run deletion: %w", err)
	}
	return nil
}

func (d *DB) SaveRun(ctx context.Context, in RunInput) error {
	// A run normally gets its ID from CreateRun before its queue job is
	// inserted. Allocate one here too so inserting a completed run directly
	// cannot collide with IDs assigned earlier in the same database.
	if in.Run.ID == 0 {
		in.Run.ID = runIDCounter.Add(1)
	}
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Resolved before the run row is inserted or updated: the foreign key
		// to projects requires the project to exist first.
		projectID, err := ensureProject(tx, in.Run.Project)
		if err != nil {
			return err
		}
		if in.Run.ProjectID == nil {
			in.Run.ProjectID = &projectID
		}

		run, err := finalizeRun(tx, in.Run)
		if err != nil {
			return err
		}

		// A job is retried when the playbook fails, and its results are saved
		// before the failure is returned. Finalizing the same run ID again
		// must replace the earlier attempt's per-run rows: host_runs and
		// task_run_results are keyed by run ID, so a plain insert collides.
		// Task states are the latest-view table and are updated in place below.
		for _, model := range []any{&HostRun{}, &TaskRunResult{}} {
			if err := tx.Where("run_id = ?", run.ID).Delete(model).Error; err != nil {
				return fmt.Errorf("clear previous run results: %w", err)
			}
		}

		hostIDs, err := ensureRunHosts(tx, projectID, in.Run, runHostNames(in), run.FinishedAt)
		if err != nil {
			return err
		}
		if err := saveHostRecaps(tx, in, run.ID, hostIDs); err != nil {
			return err
		}
		changed, err := saveTaskResults(tx, in, run, hostIDs)
		if err != nil {
			return err
		}
		return touchChangedHosts(tx, changed, run.FinishedAt)
	}); err != nil {
		return err
	}
	d.logger.Debugw("run saved",
		"run", in.Run.ID,
		"project", in.Run.Project,
		"playbook", in.Run.Playbook,
		"hosts", len(in.Hosts),
		"tasks", len(in.Tasks),
	)
	return nil
}

// finalizeRun updates a run already created for a queue job, or inserts one
// when the run was saved directly. It preserves the enqueuer's job ID and any
// cancellation recorded while the job was in flight.
func finalizeRun(tx *gorm.DB, run RunRecord) (RunRecord, error) {
	var existing RunRecord
	switch err := tx.Where("id = ?", run.ID).First(&existing).Error; {
	case err == nil:
		// The job ID is written by the enqueuer after the job is inserted
		// and can race with a fast worker; never clear it when finalizing.
		if run.JobID == "" {
			run.JobID = existing.JobID
		}
		// Comment and host limit are set when the run is queued. The worker
		// builds a fresh RunRecord for the result, so keep the original values
		// unless a caller explicitly supplies new ones.
		if run.Comment == "" {
			run.Comment = existing.Comment
		}
		if run.Limit == "" {
			run.Limit = existing.Limit
		}
		if existing.Canceled {
			run.State = RunStateCancelled
			run.Canceled = true
		}
		if err := tx.Model(&RunRecord{}).Where("id = ?", run.ID).Updates(runUpdates(run)).Error; err != nil {
			return run, fmt.Errorf("update run: %w", err)
		}
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return run, err
	default:
		if err := tx.Create(&run).Error; err != nil {
			return run, fmt.Errorf("insert run: %w", err)
		}
	}
	return run, nil
}

// runHostNames collects every host seen in the recaps or task results, so
// their IDs can be resolved in one query.
func runHostNames(in RunInput) []string {
	names := map[string]struct{}{}
	for _, h := range in.Hosts {
		names[h.Host] = struct{}{}
	}
	for _, t := range in.Tasks {
		names[t.Host] = struct{}{}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	return out
}

// ensureRunHosts resolves the hosts of one run by project, name, playbook
// and inventory, creating the missing ones. Host identity includes all four
// fields, so the same hostname in another context stays a distinct row.
func ensureRunHosts(tx *gorm.DB, projectID uint64, run RunRecord, names []string, seenAt time.Time) (map[string]uint64, error) {
	ids := map[string]uint64{}
	if len(names) == 0 {
		return ids, nil
	}
	var existing []Host
	if err := tx.Where("project_id = ? AND playbook = ? AND inventory = ? AND name IN ?",
		projectID, run.Playbook, run.Inventory, names).Find(&existing).Error; err != nil {
		return nil, err
	}
	for _, h := range existing {
		ids[h.Name] = h.ID
	}
	for _, n := range names {
		if _, ok := ids[n]; ok {
			continue
		}
		h := Host{
			ProjectID: projectID,
			Name:      n, Playbook: run.Playbook, Inventory: run.Inventory,
			FirstSeenAt: seenAt,
		}
		if err := tx.Create(&h).Error; err != nil {
			return nil, fmt.Errorf("insert host %q: %w", n, err)
		}
		ids[n] = h.ID
	}
	return ids, nil
}

// saveHostRecaps writes the per-host recap row and refreshes each host's
// latest appearance and facts. Per-task history is written separately by
// saveTaskResults.
func saveHostRecaps(tx *gorm.DB, in RunInput, runID uint64, hostIDs map[string]uint64) error {
	for _, h := range in.Hosts {
		status := "ok"
		switch {
		case h.Failed > 0:
			status = "failed"
		case h.Unreachable > 0:
			status = "unreachable"
		case h.Changed > 0:
			status = "changed"
		}
		updates := map[string]any{
			"last_seen_at": in.Run.FinishedAt,
			"last_run_at":  in.Run.FinishedAt,
			"last_status":  status,
		}
		if facts := in.Facts[h.Host]; len(facts) > 0 {
			updates["facts"] = []byte(facts)
		}
		hostID := hostIDs[h.Host]
		if err := tx.Model(&Host{}).Where("id = ?", hostID).Updates(updates).Error; err != nil {
			return err
		}
		hr := toHostRunModel(runID, hostID, h)
		if err := tx.Create(&hr).Error; err != nil {
			return fmt.Errorf("insert host run: %w", err)
		}
	}
	return nil
}

// saveTaskResults appends the history rows and upserts the latest-state view.
// It returns the hosts whose last-change timestamp must be refreshed.
func saveTaskResults(tx *gorm.DB, in RunInput, run RunRecord, hostIDs map[string]uint64) (map[uint64]struct{}, error) {
	changed := map[uint64]struct{}{}
	taskRuns := make([]TaskRunResult, 0, len(in.Tasks))
	for _, t := range in.Tasks {
		hostID := hostIDs[t.Host]
		taskRuns = append(taskRuns, TaskRunResult{
			RunID: run.ID, HostID: hostID, Task: t.Task, Status: t.Status,
			Diff: t.LastDiff, Error: t.LastError, FinishedAt: run.FinishedAt,
		})
		var ts TaskState
		err := tx.Where("host_id = ? AND task = ?", hostID, t.Task).First(&ts).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			ts = TaskState{HostID: hostID, Task: t.Task}
		} else if err != nil {
			return nil, err
		}
		ts.LastRunID = &run.ID
		ts.LastRunAt = run.FinishedAt
		ts.LastStatus = t.Status
		if t.Status == "changed" {
			ts.LastChangedAt = &run.FinishedAt
			ts.LastDiff = t.LastDiff
			changed[hostID] = struct{}{}
		}
		if t.Status == "failed" {
			ts.LastError = t.LastError
		}
		if err := tx.Save(&ts).Error; err != nil {
			return nil, err
		}
	}
	if len(taskRuns) > 0 {
		if err := tx.Create(&taskRuns).Error; err != nil {
			return nil, fmt.Errorf("insert task history: %w", err)
		}
	}
	return changed, nil
}

func touchChangedHosts(tx *gorm.DB, ids map[uint64]struct{}, at time.Time) error {
	for id := range ids {
		if err := tx.Model(&Host{}).Where("id = ?", id).Update("last_change_at", at).Error; err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) ListRuns(ctx context.Context, limit int) ([]RunRecord, error) {
	var runs []RunRecord
	q := d.gdb.WithContext(ctx).Order("id DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Find(&runs).Error; err != nil {
		return nil, err
	}
	return runs, nil
}

func (d *DB) Run(ctx context.Context, id uint64) (RunRecord, error) {
	var run RunRecord
	if err := d.gdb.WithContext(ctx).First(&run, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return RunRecord{}, fmt.Errorf("run %d: %w", id, ErrNotFound)
		}
		return RunRecord{}, err
	}
	return run, nil
}

func (d *DB) ListHosts(ctx context.Context) ([]HostRecord, error) {
	// The project name is the project exposed by the APIs; it is not stored
	// on hosts anymore, so the host view joins projects to get it.
	type hostWithRunRow struct {
		Host
		Project        string     `gorm:"column:project"`
		RunID          *uint64    `gorm:"column:last_run_id"`
		RunPlaybook    *string    `gorm:"column:last_run_playbook"`
		RunStartedAt   *time.Time `gorm:"column:last_run_started_at"`
		RunDurationMS  *int64     `gorm:"column:last_run_duration_ms"`
		RunExitCode    *int       `gorm:"column:last_run_exit_code"`
		RunSuccess     *bool      `gorm:"column:last_run_success"`
		RunStatus      *string    `gorm:"column:last_run_status"`
		RunOk          *int       `gorm:"column:last_run_ok"`
		RunChanged     *int       `gorm:"column:last_run_changed"`
		RunFailed      *int       `gorm:"column:last_run_failed"`
		RunUnreachable *int       `gorm:"column:last_run_unreachable"`
		RunSkipped     *int       `gorm:"column:last_run_skipped"`
		RunRescued     *int       `gorm:"column:last_run_rescued"`
		RunIgnored     *int       `gorm:"column:last_run_ignored"`
	}
	var rows []hostWithRunRow
	// The same hostname can have one row per playbook/inventory context; the
	// host view only shows its latest appearance per project. ROW_NUMBER is
	// used instead of PostgreSQL's SELECT DISTINCT ON so the query is portable
	// to SQLite. (last_run_at IS NULL) DESC mirrors PostgreSQL's default
	// NULLS-FIRST ordering for a DESC column. The second CTE picks the newest
	// recap per playbook in one query, so listing hosts never needs a follow-up
	// request per host to learn about its runs.
	if err := d.gdb.WithContext(ctx).
		Raw(`WITH latest_hosts AS (
				SELECT * FROM (
					SELECT h.*, c.name AS project,
						ROW_NUMBER() OVER (
							PARTITION BY c.name, h.name
							ORDER BY (h.last_run_at IS NULL) DESC, h.last_run_at DESC, h.id DESC
						) AS rn
					FROM hosts h
					JOIN projects c ON c.id = h.project_id
				) h
				WHERE h.rn = 1
			), latest_runs AS (
				SELECT * FROM (
					SELECT c.name AS project, h.name AS hostname, r.playbook,
						hr.run_id, hr.status, hr.ok, hr.changed, hr.failed,
						hr.unreachable, hr.skipped, hr.rescued, hr.ignored,
						r.started_at, r.duration_ms, r.exit_code, r.success,
						ROW_NUMBER() OVER (
							PARTITION BY c.name, h.name, r.playbook
							ORDER BY r.id DESC
						) AS rn
					FROM host_runs hr
					JOIN hosts h ON h.id = hr.host_id
					JOIN projects c ON c.id = h.project_id
					JOIN runs r ON r.id = hr.run_id
				) rr
				WHERE rr.rn = 1
			)
			SELECT lh.*,
				lr.playbook AS last_run_playbook,
				lr.run_id AS last_run_id,
				lr.started_at AS last_run_started_at,
				lr.duration_ms AS last_run_duration_ms,
				lr.exit_code AS last_run_exit_code,
				lr.success AS last_run_success,
				lr.status AS last_run_status,
				lr.ok AS last_run_ok,
				lr.changed AS last_run_changed,
				lr.failed AS last_run_failed,
				lr.unreachable AS last_run_unreachable,
				lr.skipped AS last_run_skipped,
				lr.rescued AS last_run_rescued,
				lr.ignored AS last_run_ignored
			FROM latest_hosts lh
			LEFT JOIN latest_runs lr
				ON lr.project = lh.project AND lr.hostname = lh.name
			ORDER BY lh.project, lh.name, lr.playbook`).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]HostRecord, 0, len(rows))
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		key := row.Project + "\x00" + row.Name
		pos, ok := index[key]
		if !ok {
			out = append(out, fromHostModel(row.Host, row.Project))
			pos = len(out) - 1
			index[key] = pos
		}
		if row.RunID == nil {
			continue
		}
		run := HostRunRecord{
			RunID:      *row.RunID,
			Project:    row.Project,
			Host:       row.Name,
			Playbook:   deref(row.RunPlaybook),
			StartedAt:  deref(row.RunStartedAt),
			DurationMS: deref(row.RunDurationMS),
			ExitCode:   deref(row.RunExitCode),
			Success:    deref(row.RunSuccess),
			Status:     deref(row.RunStatus),
			TaskCounters: TaskCounters{
				Ok:          deref(row.RunOk),
				Changed:     deref(row.RunChanged),
				Failed:      deref(row.RunFailed),
				Unreachable: deref(row.RunUnreachable),
				Skipped:     deref(row.RunSkipped),
				Rescued:     deref(row.RunRescued),
				Ignored:     deref(row.RunIgnored),
			},
		}
		record := &out[pos]
		if record.LastRuns == nil {
			record.LastRuns = make(map[string]HostRunRecord)
		}
		record.LastRuns[run.Playbook] = run
		if record.LastRun == nil || run.RunID > record.LastRun.RunID {
			latest := run
			record.LastRun = &latest
		}
	}
	return out, nil
}

// deref turns a nullable scan column into its zero value when the SQL join
// produced no matching run.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func (d *DB) HostRuns(ctx context.Context, host string, limit int) ([]HostRunRecord, error) {
	type row struct {
		HostRun
		HostName   string    `gorm:"column:hostname"`
		HostTarget string    `gorm:"column:hosttarget"`
		Playbook   string    `gorm:"column:playbook"`
		StartedAt  time.Time `gorm:"column:started_at"`
		DurationMS int64     `gorm:"column:duration_ms"`
		ExitCode   int       `gorm:"column:exit_code"`
		Success    bool      `gorm:"column:success"`
	}
	var rows []row
	// host_runs is keyed by (run_id, host_id), so a given host name has at
	// most one row per run; no dedup is needed. A plain SELECT (rather than
	// PostgreSQL's DISTINCT ON (r.id)) keeps the query portable to SQLite.
	q := d.gdb.WithContext(ctx).Model(&HostRun{}).
		Joins("JOIN hosts h ON h.id = host_runs.host_id").
		Joins("JOIN projects c ON c.id = h.project_id").
		Joins("JOIN runs r ON r.id = host_runs.run_id").
		Select("host_runs.*, h.name AS hostname, c.name AS hosttarget, r.playbook, r.started_at, r.duration_ms, r.exit_code, r.success").
		Where("h.name = ?", host).
		Order("r.id DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]HostRunRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, HostRunRecord{
			RunID: r.RunID, Project: r.HostTarget, Host: r.HostName, Playbook: r.Playbook,
			StartedAt: r.StartedAt, DurationMS: r.DurationMS, ExitCode: r.ExitCode, Success: r.Success,
			Status: r.Status, TaskCounters: r.TaskCounters,
		})
	}
	return out, nil
}

func (d *DB) HostChanges(ctx context.Context, host string, limit int) ([]TaskStateRecord, error) {
	type row struct {
		TaskState
		HostName   string `gorm:"column:hostname"`
		HostTarget string `gorm:"column:hosttarget"`
	}
	var rows []row
	if err := d.gdb.WithContext(ctx).Model(&TaskState{}).
		Joins("JOIN hosts h ON h.id = task_states.host_id").
		Joins("JOIN projects c ON c.id = h.project_id").
		Select("task_states.*, h.name AS hostname, c.name AS hosttarget").
		Where("h.name = ?", host).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	// Keep the newest state per (project, hostname, task) when a hostname has
	// rows in several contexts, then restore the recency ordering.
	latest := map[string]row{}
	for _, r := range rows {
		key := r.HostTarget + "\x00" + r.HostName + "\x00" + r.Task
		prev, ok := latest[key]
		if !ok || r.LastRunAt.After(prev.LastRunAt) ||
			(r.LastRunAt.Equal(prev.LastRunAt) && r.ID > prev.ID) {
			latest[key] = r
		}
	}
	rows = rows[:0]
	for _, r := range latest {
		rows = append(rows, r)
	}
	when := func(r row) time.Time {
		if r.LastChangedAt != nil {
			return *r.LastChangedAt
		}
		return r.LastRunAt
	}
	sort.Slice(rows, func(i, j int) bool { return when(rows[i]).After(when(rows[j])) })
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]TaskStateRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, TaskStateRecord{
			Project:       r.HostTarget,
			Host:          r.HostName,
			Task:          r.Task,
			Status:        r.LastStatus,
			LastRunID:     deref(r.LastRunID),
			LastRunAt:     r.LastRunAt,
			LastChangedAt: r.LastChangedAt,
			LastDiff:      r.LastDiff,
			LastError:     r.LastError,
		})
	}
	return out, nil
}

func (d *DB) RunTasks(ctx context.Context, runID uint64) ([]TaskRunRecord, error) {
	var run RunRecord
	if err := d.gdb.WithContext(ctx).Select("id").First(&run, runID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("run %d: %w", runID, ErrNotFound)
		}
		return nil, err
	}

	type row struct {
		TaskRunResult
		HostName   string `gorm:"column:hostname"`
		HostTarget string `gorm:"column:hosttarget"`
	}
	var rows []row
	if err := d.gdb.WithContext(ctx).Model(&TaskRunResult{}).
		Joins("JOIN hosts h ON h.id = task_run_results.host_id").
		Joins("JOIN projects c ON c.id = h.project_id").
		Select("task_run_results.*, h.name AS hostname, c.name AS hosttarget").
		Where("task_run_results.run_id = ?", runID).
		Order("task_run_results.id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]TaskRunRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, TaskRunRecord{
			ID:         r.ID,
			RunID:      r.RunID,
			Project:    r.HostTarget,
			Host:       r.HostName,
			Task:       r.Task,
			Status:     r.Status,
			Diff:       r.Diff,
			Error:      r.Error,
			FinishedAt: r.FinishedAt,
		})
	}
	return out, nil
}

// PruneRuns removes finished runs of one project that exceed the policy.
// Queued and running runs are kept so an in-flight River job cannot recreate
// a purged record when it finishes. Child rows are removed in the same
// transaction; the foreign keys cascade the same, and the ON DELETE SET NULL
// on task_states.last_run_id clears the run link of surviving latest-state
// rows.
func (d *DB) PruneRuns(ctx context.Context, project string, policy RetentionPolicy) (PruneResult, error) {
	var out PruneResult
	if !policy.Enabled() {
		return out, nil
	}

	type candidate struct {
		ID         uint64
		StartedAt  time.Time
		FinishedAt time.Time
	}
	var rows []candidate
	if err := d.gdb.WithContext(ctx).Model(&RunRecord{}).
		Select("id", "started_at", "finished_at").
		Where("project = ?", project).
		Where("state NOT IN ?", []string{RunStateQueued, RunStateRunning}).
		Order("id DESC").
		Scan(&rows).Error; err != nil {
		return out, fmt.Errorf("list runs for retention: %w", err)
	}

	cutoff := time.Now().UTC().Add(-policy.MaxAge)
	ids := make([]uint64, 0, len(rows))
	keptCount := 0
	for _, r := range rows {
		remove := false
		if policy.MaxAge > 0 {
			timestamp := r.FinishedAt
			if timestamp.IsZero() {
				timestamp = r.StartedAt
			}
			remove = !timestamp.IsZero() && timestamp.Before(cutoff)
		}
		if !remove && policy.MaxCount > 0 && keptCount >= policy.MaxCount {
			remove = true
		}
		if remove {
			ids = append(ids, r.ID)
		} else {
			keptCount++
		}
	}
	if len(ids) == 0 {
		return out, nil
	}

	tx := d.gdb.WithContext(ctx).Begin()
	if tx.Error != nil {
		return out, fmt.Errorf("begin retention transaction: %w", tx.Error)
	}
	// Latest-state rows are kept, but must not link to a deleted run. The
	// foreign key is ON DELETE SET NULL, so clearing the reference to NULL
	// (0 is no longer a valid run ID) keeps them consistent.
	if err := tx.Model(&TaskState{}).Where("last_run_id IN ?", ids).
		Update("last_run_id", nil).Error; err != nil {
		tx.Rollback()
		return out, fmt.Errorf("clear task state run links: %w", err)
	}
	remove := func(name string, model any, where string) (int64, error) {
		res := tx.Where(where, ids).Delete(model)
		if res.Error != nil {
			tx.Rollback()
			return 0, fmt.Errorf("delete %s: %w", name, res.Error)
		}
		return res.RowsAffected, nil
	}
	var err error
	if out.HostRuns, err = remove("host run history", &HostRun{}, "run_id IN ?"); err != nil {
		return out, err
	}
	if out.TaskResults, err = remove("task results", &TaskRunResult{}, "run_id IN ?"); err != nil {
		return out, err
	}
	if out.Runs, err = remove("runs", &RunRecord{}, "id IN ?"); err != nil {
		return out, err
	}
	if err := tx.Commit().Error; err != nil {
		return out, fmt.Errorf("commit retention transaction: %w", err)
	}
	return out, nil
}

// PruneHosts removes hosts of one project whose last sight in a playbook
// recap is older than delay. Per-host history is deleted in the same
// transaction as the host rows.
func (d *DB) PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error) {
	if delay <= 0 {
		return 0, nil
	}

	type candidate struct {
		ID          uint64
		FirstSeenAt time.Time
		LastSeenAt  time.Time
	}
	var rows []candidate
	if err := d.gdb.WithContext(ctx).Model(&Host{}).
		Select("id", "first_seen_at", "last_seen_at").
		Where("project_id IN (SELECT id FROM projects WHERE name = ?)", project).
		Scan(&rows).Error; err != nil {
		return 0, fmt.Errorf("list hosts for cleanup: %w", err)
	}

	cutoff := time.Now().UTC().Add(-delay)
	ids := make([]uint64, 0, len(rows))
	for _, h := range rows {
		lastSeen := h.LastSeenAt
		if lastSeen.IsZero() {
			lastSeen = h.FirstSeenAt
		}
		if !lastSeen.IsZero() && lastSeen.Before(cutoff) {
			ids = append(ids, h.ID)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}

	tx := d.gdb.WithContext(ctx).Begin()
	if tx.Error != nil {
		return 0, fmt.Errorf("begin host cleanup transaction: %w", tx.Error)
	}
	for _, table := range []struct {
		name  string
		model any
	}{
		{"host runs", &HostRun{}},
		{"task results", &TaskRunResult{}},
		{"task states", &TaskState{}},
	} {
		if err := tx.Where("host_id IN ?", ids).Delete(table.model).Error; err != nil {
			tx.Rollback()
			return 0, fmt.Errorf("delete %s: %w", table.name, err)
		}
	}
	res := tx.Where("id IN ?", ids).Delete(&Host{})
	if res.Error != nil {
		tx.Rollback()
		return 0, fmt.Errorf("delete hosts: %w", res.Error)
	}
	if err := tx.Commit().Error; err != nil {
		return 0, fmt.Errorf("commit host cleanup transaction: %w", err)
	}
	return res.RowsAffected, nil
}

func (d *DB) Close() error {
	sqlDB, err := d.gdb.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func toHostRunModel(runID, hostID uint64, h HostRunRecord) HostRun {
	return HostRun{RunID: runID, HostID: hostID, Status: h.Status, TaskCounters: h.TaskCounters}
}

func fromHostModel(h Host, project string) HostRecord {
	groups := []string{}
	for _, g := range strings.Split(h.Groups, ",") {
		if g != "" {
			groups = append(groups, g)
		}
	}
	return HostRecord{
		Project:      project,
		Name:         h.Name,
		IP:           h.IP,
		User:         h.User,
		Groups:       groups,
		FirstSeenAt:  h.FirstSeenAt,
		LastSeenAt:   h.LastSeenAt,
		LastRunAt:    h.LastRunAt,
		LastStatus:   h.LastStatus,
		LastChangeAt: h.LastChangeAt,
		Facts:        json.RawMessage(h.Facts),
	}
}
