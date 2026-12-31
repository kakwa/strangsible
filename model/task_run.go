package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// TaskRun is one task result of one run, append-only. The latest state of a
// task on a host is derived by taking the newest TaskRun row per (host, task).
type TaskRun struct {
	ID         uint64    `gorm:"primaryKey"`
	RunID      uuid.UUID `gorm:"type:uuid;index"`
	HostID     uint64    `gorm:"index"`
	Task       string    `gorm:"size:512"`
	Status     string
	Diff       string `gorm:"type:text"`
	Error      string
	FinishedAt time.Time
	Run        *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host       *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}

func (TaskRun) TableName() string { return "task_runs" }

func (d *DB) taskRunsQuery(ctx context.Context) *gorm.DB {
	return d.gdb.WithContext(ctx).Model(&TaskRun{}).
		Joins("JOIN hosts h ON h.id = task_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Select("task_runs.*, c.name AS project, h.name AS host")
}

func (d *DB) RunTasks(ctx context.Context, runID uuid.UUID) ([]TaskRunRecord, error) {
	return d.RunTasksAfter(ctx, runID, 0)
}

// RunTasksAfter returns the task results of runID with ID strictly greater than
// afterID, ordered oldest first (id ASC). Passing afterID == 0 returns all tasks.
func (d *DB) RunTasksAfter(ctx context.Context, runID uuid.UUID, afterID uint64) ([]TaskRunRecord, error) {
	if _, err := firstWhere[RunRecord](d.gdb.WithContext(ctx).Select("id"),
		fmt.Errorf("run %s: %w", runID, ErrNotFound), "id = ?", runID); err != nil {
		return nil, err
	}
	q := d.taskRunsQuery(ctx).Where("task_runs.run_id = ?", runID)
	if afterID > 0 {
		q = q.Where("task_runs.id > ?", afterID)
	}
	out := []TaskRunRecord{}
	if err := q.Order("task_runs.id ASC").Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// HasHostTaskRuns reports whether runID has at least one recorded task for
// host in the given project and playbook.
func (d *DB) HasHostTaskRuns(ctx context.Context, runID uuid.UUID, project, playbook, host string) (bool, error) {
	var count int64
	if err := d.gdb.WithContext(ctx).Model(&TaskRun{}).
		Joins("JOIN hosts h ON h.id = task_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Where("task_runs.run_id = ? AND c.name = ? AND p.name = ? AND h.name = ?", runID, project, playbook, host).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// RecordTaskRun appends one task result for an in-flight run as soon as it
// completes, ensuring the host row exists under the run's playbook and
// notifying any local subscribers watching runID.
func (d *DB) RecordTaskRun(ctx context.Context, runID uuid.UUID, project, playbook string, rec TaskRunRecord) (TaskRunRecord, error) {
	finishedAt := rec.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	var saved TaskRunRecord
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		proj, err := firstWhere[Project](tx, fmt.Errorf("project %q: %w", project, ErrNotFound), "name = ?", project)
		if err != nil {
			return err
		}
		pb, err := firstWhere[Playbook](tx, fmt.Errorf("playbook %q in project %q: %w", playbook, project, ErrNotFound),
			"project_id = ? AND name = ?", proj.ID, playbook)
		if err != nil {
			return err
		}
		hostIDs, err := ensureRunHosts(tx, pb.ID, []string{rec.Host}, finishedAt)
		if err != nil {
			return err
		}
		hostID := hostIDs[rec.Host]
		row := TaskRun{
			RunID:      runID,
			HostID:     hostID,
			Task:       rec.Task,
			Status:     rec.Status,
			Diff:       rec.Diff,
			Error:      rec.Error,
			FinishedAt: finishedAt,
		}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("insert task run: %w", err)
		}
		if rec.Status == "changed" {
			if err := touchChangedHosts(tx, map[uint64]struct{}{hostID: {}}, finishedAt); err != nil {
				return err
			}
		}
		saved = TaskRunRecord{
			ID:         row.ID,
			RunID:      runID,
			Project:    project,
			Host:       rec.Host,
			Task:       rec.Task,
			Status:     rec.Status,
			Diff:       rec.Diff,
			Error:      rec.Error,
			FinishedAt: finishedAt,
		}
		return nil
	}); err != nil {
		return TaskRunRecord{}, err
	}
	d.notifyRun(runID)
	return saved, nil
}

// TaskChanges returns recent task_runs with status "changed" for a project and
// playbook, optionally scoped to one host and filtered by a case-insensitive
// substring match on task name, ordered newest first.
func (d *DB) TaskChanges(ctx context.Context, project, playbook, host, taskFilter string, limit int) ([]TaskRunRecord, error) {
	q := d.taskRunsQuery(ctx).
		Where("task_runs.status = ? AND c.name = ? AND p.name = ?", "changed", project, playbook)
	if host != "" {
		q = q.Where("h.name = ?", host)
	}
	if taskFilter != "" {
		q = q.Where("LOWER(task_runs.task) LIKE ?", "%"+strings.ToLower(taskFilter)+"%")
	}
	q = q.Order("task_runs.finished_at DESC, task_runs.id DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	out := []TaskRunRecord{}
	if err := q.Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) HostChanges(ctx context.Context, host string, limit int) ([]TaskStateRecord, error) {
	var rows []TaskRunRecord
	if err := d.taskRunsQuery(ctx).
		Where("h.name = ?", host).
		Order("task_runs.finished_at DESC, task_runs.id DESC").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(rows))
	out := make([]TaskStateRecord, 0, len(rows))
	for _, r := range rows {
		key := r.Project + "\x00" + r.Host + "\x00" + r.Task
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		rec := TaskStateRecord{
			Project:   r.Project,
			Host:      r.Host,
			Task:      r.Task,
			Status:    r.Status,
			LastRunID: r.RunID,
			LastRunAt: r.FinishedAt,
			LastDiff:  r.Diff,
			LastError: r.Error,
		}
		if r.Status == "changed" {
			changedAt := r.FinishedAt
			rec.LastChangedAt = &changedAt
		}
		out = append(out, rec)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// saveTaskResults appends the run's task results and returns the hosts whose
// last-change timestamp must be refreshed.
func saveTaskResults(tx *gorm.DB, in RunInput, run RunRecord, hostIDs map[string]uint64) (map[uint64]struct{}, error) {
	changed := map[uint64]struct{}{}
	taskRuns := make([]TaskRun, 0, len(in.Tasks))
	for _, t := range in.Tasks {
		hostID := hostIDs[t.Host]
		at := t.LastRunAt
		if at.IsZero() {
			at = run.FinishedAt
		}
		taskRuns = append(taskRuns, TaskRun{
			RunID: run.ID, HostID: hostID, Task: t.Task, Status: t.Status,
			Diff: t.LastDiff, Error: t.LastError, FinishedAt: at,
		})
		if t.Status == "changed" {
			changed[hostID] = struct{}{}
		}
	}
	if len(taskRuns) > 0 {
		if err := tx.Create(&taskRuns).Error; err != nil {
			return nil, fmt.Errorf("insert task history: %w", err)
		}
	}
	return changed, nil
}
