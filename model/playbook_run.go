package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// RunRecord is one playbook execution: the playbook_runs-table row and the Store record.
// Per-host results live in host_runs; ordered task outcomes in task_runs.
type RunRecord struct {
	ID               uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	ProjectID        *uint64   `gorm:"index"`
	PlaybookID       *uint64   `gorm:"index"`
	Project          string    `gorm:"size:255;index" json:"project"`
	Playbook         string    `gorm:"size:512;index" json:"playbook"`
	StartedAt        time.Time `json:"started_at"`
	FinishedAt       time.Time `gorm:"index" json:"finished_at"`
	DurationMS       int64     `json:"duration_ms"`
	ExitCode         int       `json:"exit_code"`
	Success          bool      `json:"success"`
	Hosts            int       `json:"hosts"`
	ChangedHosts     int       `json:"changed_hosts"`
	FailedHosts      int       `json:"failed_hosts"`
	UnreachableHosts int       `json:"unreachable_hosts"`
	State            string    `gorm:"size:32;index" json:"state,omitempty"`
	CurrentTask      string    `gorm:"size:512" json:"current_task,omitempty"`
	Canceled         bool      `json:"canceled,omitempty"`
	Check            bool      `json:"check,omitempty"`
	Limit            string    `gorm:"column:host_limit;size:512" json:"limit,omitempty"`
	JobID            string    `gorm:"size:64;index" json:"job_id,omitempty"`
	ErrorMessage     string    `gorm:"column:error_message;type:text" json:"error,omitempty"`
}

func (RunRecord) TableName() string { return "playbook_runs" }

func newRunID() (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate run ID: %w", err)
	}
	return id, nil
}

func (d *DB) CreateRun(ctx context.Context, in *RunRecord) error {
	if in.ID == uuid.Nil {
		id, err := newRunID()
		if err != nil {
			return err
		}
		in.ID = id
	}
	if in.StartedAt.IsZero() {
		in.StartedAt = time.Now().UTC()
	}
	if in.State == "" {
		in.State = RunStateQueued
	}
	if in.ProjectID == nil {
		id, err := d.ProjectID(ctx, in.Project)
		if err != nil {
			return err
		}
		in.ProjectID = &id
	}
	if err := d.gdb.WithContext(ctx).Create(in).Error; err != nil {
		return fmt.Errorf("insert run: %w", err)
	}
	d.notifyRun(in.ID)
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
		"state":        r.State,
		"current_task": r.CurrentTask,
		"canceled":     r.Canceled, "check": r.Check,
		"host_limit": r.Limit, "job_id": r.JobID,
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
	d.notifyRun(in.ID)
	return nil
}

// UpdateRunCurrentTask records the name of the task Ansible is currently
// running on runID and wakes any local subscribers watching the run.
func (d *DB) UpdateRunCurrentTask(ctx context.Context, runID uuid.UUID, task string) error {
	res := d.gdb.WithContext(ctx).Model(&RunRecord{}).
		Where("id = ?", runID).
		Update("current_task", task)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	d.notifyRun(runID)
	return nil
}

// ClearRunResults removes any prior host_runs and task_runs for runID before
// a retried attempt begins recording fresh results.
func (d *DB) ClearRunResults(ctx context.Context, runID uuid.UUID) error {
	return d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, model := range []any{&HostRun{}, &TaskRun{}} {
			if err := tx.Where("run_id = ?", runID).Delete(model).Error; err != nil {
				return fmt.Errorf("clear previous run results: %w", err)
			}
		}
		return nil
	})
}

// deleteRuns removes the runs and their dependent rows explicitly (SQLite does
// not enforce FKs): task-state links are cleared, host runs and results deleted.
func deleteRuns(tx *gorm.DB, ids []uuid.UUID) (hostRuns, taskResults, runs int64, err error) {
	res := tx.Where("run_id IN ?", ids).Delete(&HostRun{})
	if res.Error != nil {
		return 0, 0, 0, fmt.Errorf("delete host run history: %w", res.Error)
	}
	hostRuns = res.RowsAffected
	res = tx.Where("run_id IN ?", ids).Delete(&TaskRun{})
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

func (d *DB) DeleteRun(ctx context.Context, id uuid.UUID) error {
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		_, _, runs, err := deleteRuns(tx, []uuid.UUID{id})
		if err != nil {
			return err
		}
		if runs == 0 {
			return ErrNotFound
		}
		return nil
	}); err != nil {
		return err
	}
	d.notifyRun(id)
	return nil
}

func (d *DB) SaveRun(ctx context.Context, in RunInput) error {
	// Allocate an ID here too so inserting a completed run directly cannot collide
	// with IDs assigned earlier in the same database.
	if in.Run.ID == uuid.Nil {
		id, err := newRunID()
		if err != nil {
			return err
		}
		in.Run.ID = id
	}
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		project, err := firstWhere[Project](tx, fmt.Errorf("project %q: %w", in.Run.Project, ErrNotFound), "name = ?", in.Run.Project)
		if err != nil {
			return err
		}
		if in.Run.ProjectID == nil {
			in.Run.ProjectID = &project.ID
		}

		pb, err := firstWhere[Playbook](tx, fmt.Errorf("playbook %q in project %q: %w", in.Run.Playbook, in.Run.Project, ErrNotFound),
			"project_id = ? AND name = ?", project.ID, in.Run.Playbook)
		if err != nil {
			return err
		}

		if in.Run.PlaybookID == nil {
			in.Run.PlaybookID = &pb.ID
		}

		run, err := finalizeRun(tx, in.Run)
		if err != nil {
			return err
		}

		// A retried job reuses the run ID, so replace its per-run rows first;
		// when task results were already streamed via RecordTaskRun, preserve
		// them (along with their per-task timestamps and IDs) and replace only
		// host_runs.
		if err := tx.Where("run_id = ?", run.ID).Delete(&HostRun{}).Error; err != nil {
			return fmt.Errorf("clear previous host run results: %w", err)
		}
		if !in.TasksRecorded {
			if err := tx.Where("run_id = ?", run.ID).Delete(&TaskRun{}).Error; err != nil {
				return fmt.Errorf("clear previous task run results: %w", err)
			}
		}

		hostIDs, err := ensureRunHosts(tx, pb.ID, runHostNames(in), run.FinishedAt)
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
		if in.TasksRecorded {
			for _, h := range in.Hosts {
				if h.Changed > 0 {
					if hid, ok := hostIDs[h.Host]; ok {
						changed[hid] = struct{}{}
					}
				}
			}
		}
		return touchChangedHosts(tx, changed, run.FinishedAt)
	}); err != nil {
		return err
	}
	d.notifyRun(in.Run.ID)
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
		// Host limit is set at queue time; the worker builds a fresh
		// RunRecord, so keep the original unless the caller supplies a new one.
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

func (d *DB) Run(ctx context.Context, id uuid.UUID) (RunRecord, error) {
	return firstWhere[RunRecord](d.gdb.WithContext(ctx), fmt.Errorf("run %s: %w", id, ErrNotFound), "id = ?", id)
}

// PruneRuns removes finished runs of one project beyond the policy, keeping
// queued and running ones so an in-flight job cannot recreate a purged record.
func (d *DB) PruneRuns(ctx context.Context, project string, policy RetentionPolicy) (PruneResult, error) {
	var out PruneResult
	if !policy.Enabled() {
		return out, nil
	}

	type candidate struct {
		ID         uuid.UUID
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
	ids := make([]uuid.UUID, 0, len(rows))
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
