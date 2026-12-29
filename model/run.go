package store

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
)

// RunRecord is one playbook execution: the runs-table row and the Store record.
// Per-host results live in host_runs; ordered task outcomes in task_run_results.
type RunRecord struct {
	ID uint64 `gorm:"primaryKey" json:"id"`
	// ProjectID links the run to its project so deleting a project removes its
	// history; filled by CreateRun and SaveRun. ProjectRef is the associated row.
	ProjectID    *uint64   `gorm:"index"`
	ProjectRef   *Project  `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Project      string    `gorm:"size:255;index" json:"project"`
	Playbook     string    `gorm:"size:512;index" json:"playbook"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `gorm:"index" json:"finished_at"`
	DurationMS   int64     `json:"duration_ms"`
	ExitCode     int       `json:"exit_code"`
	Success      bool      `json:"success"`
	Hosts        int       `json:"hosts"`
	ChangedHosts int       `json:"changed_hosts"`
	FailedHosts  int       `json:"failed_hosts"`
	// UnreachableHosts counts hosts ansible could not reach at all; ansible exits 4
	// for them, so they are never part of a successful run nor failed hosts.
	UnreachableHosts int    `json:"unreachable_hosts"`
	State            string `gorm:"size:32;index" json:"state,omitempty"`
	// Canceled records when cancellation was requested for the run.
	Canceled bool `json:"canceled,omitempty"`
	// Check records a dry run triggered with --check.
	Check bool `json:"check,omitempty"`
	// Comment is the optional note supplied by a manual trigger.
	Comment string `gorm:"size:1024" json:"comment,omitempty"`
	// Limit is the Ansible host pattern this run was restricted to. Host-scoped
	// triggers always set it to the host named in the URL.
	Limit string `gorm:"column:host_limit;size:512" json:"limit,omitempty"`
	// JobID is the queue job that executes this run, when available.
	JobID string `gorm:"size:64;index" json:"job_id,omitempty"`
	// Inventory is the inventory file/path used by this run. Together with
	// Project and Playbook it identifies a host's context.
	Inventory string `gorm:"size:1024" json:"inventory,omitempty"`
	// ErrorMessage explains the failure, with the captured output tail when available;
	// it survives per-task rows so result-less failures stay diagnosable.
	ErrorMessage string `gorm:"column:error_message;type:text" json:"error,omitempty"`
}

func (RunRecord) TableName() string { return "runs" }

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
	// The FK to projects requires a project row first; create the placeholder when
	// the startup sync has not run yet (tests, ad-hoc projects).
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

// deleteRuns removes the runs and their dependent rows explicitly (SQLite does
// not enforce FKs): task-state links are cleared, host runs and results deleted.
func deleteRuns(tx *gorm.DB, ids []uint64) (hostRuns, taskResults, runs int64, err error) {
	if err := tx.Model(&TaskState{}).Where("last_run_id IN ?", ids).
		Update("last_run_id", nil).Error; err != nil {
		return 0, 0, 0, fmt.Errorf("clear task state run links: %w", err)
	}
	res := tx.Where("run_id IN ?", ids).Delete(&HostRun{})
	if res.Error != nil {
		return 0, 0, 0, fmt.Errorf("delete host run history: %w", res.Error)
	}
	hostRuns = res.RowsAffected
	res = tx.Where("run_id IN ?", ids).Delete(&TaskRunResult{})
	if res.Error != nil {
		return 0, 0, 0, fmt.Errorf("delete task results: %w", res.Error)
	}
	taskResults = res.RowsAffected
	res = tx.Where("id IN ?", ids).Delete(&RunRecord{})
	if res.Error != nil {
		return 0, 0, 0, fmt.Errorf("delete run: %w", res.Error)
	}
	return hostRuns, taskResults, res.RowsAffected, nil
}

func (d *DB) DeleteRun(ctx context.Context, id uint64) error {
	return d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, _, runs, err := deleteRuns(tx, []uint64{id})
		if err != nil {
			return err
		}
		if runs == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (d *DB) SaveRun(ctx context.Context, in RunInput) error {
	// Allocate an ID here too so inserting a completed run directly cannot collide
	// with IDs assigned earlier in the same database.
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

		// A retried job reuses the run ID, so replace its per-run rows first; they
		// are keyed by run ID. Task states are the latest view, updated below.
		for _, model := range []any{&HostRun{}, &TaskRunResult{}} {
			if err := tx.Where("run_id = ?", run.ID).Delete(model).Error; err != nil {
				return fmt.Errorf("clear previous run results: %w", err)
			}
		}

		playbookID, err := ensurePlaybook(tx, projectID, in.Run.Playbook, in.Run.Inventory)
		if err != nil {
			return err
		}
		hostIDs, err := ensureRunHosts(tx, playbookID, runHostNames(in), run.FinishedAt)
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

// finalizeRun updates a run already created for a queue job or inserts a
// directly saved one, preserving the job ID and any in-flight cancellation.
func finalizeRun(tx *gorm.DB, run RunRecord) (RunRecord, error) {
	var existing RunRecord
	switch err := tx.Where("id = ?", run.ID).First(&existing).Error; {
	case err == nil:
		// The job ID is written by the enqueuer after the job is inserted
		// and can race with a fast worker; never clear it when finalizing.
		if run.JobID == "" {
			run.JobID = existing.JobID
		}
		// Comment and host limit are set at queue time; the worker builds a fresh
		// RunRecord, so keep the originals unless the caller supplies new ones.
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

// PruneRuns removes finished runs of one project beyond the policy, keeping
// queued and running ones so an in-flight job cannot recreate a purged record.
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

	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var hostRuns, taskResults, runs int64
		var err error
		if hostRuns, taskResults, runs, err = deleteRuns(tx, ids); err != nil {
			return err
		}
		out.HostRuns, out.TaskResults, out.Runs = hostRuns, taskResults, runs
		return nil
	}); err != nil {
		return out, err
	}
	return out, nil
}
