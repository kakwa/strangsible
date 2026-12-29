package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// TaskRun is one task result of one run, append-only. The latest state of a
// task on a host is derived by taking the newest TaskRun row per (host, task).
type TaskRun struct {
	ID         uint64     `gorm:"primaryKey"`
	RunID      uuid.UUID  `gorm:"type:uuid;index"`
	HostID     uint64     `gorm:"index"`
	Task       string     `gorm:"size:512"`
	Status     string
	Diff       string     `gorm:"type:text"`
	Error      string
	FinishedAt time.Time
	Run        *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host       *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}

func (TaskRun) TableName() string { return "task_runs" }

func (d *DB) RunTasks(ctx context.Context, runID uuid.UUID) ([]TaskRunRecord, error) {
	var run RunRecord
	if err := d.gdb.WithContext(ctx).Select("id").First(&run, "id = ?", runID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("run %s: %w", runID, ErrNotFound)
		}
		return nil, err
	}

	type row struct {
		TaskRun
		HostName   string `gorm:"column:hostname"`
		HostTarget string `gorm:"column:hosttarget"`
	}
	var rows []row
	if err := d.gdb.WithContext(ctx).Model(&TaskRun{}).
		Joins("JOIN hosts h ON h.id = task_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Select("task_runs.*, h.name AS hostname, c.name AS hosttarget").
		Where("task_runs.run_id = ?", runID).
		Order("task_runs.id").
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

func (d *DB) HostChanges(ctx context.Context, host string, limit int) ([]TaskStateRecord, error) {
	type row struct {
		TaskRun
		HostName   string `gorm:"column:hostname"`
		HostTarget string `gorm:"column:hosttarget"`
	}
	var rows []row
	if err := d.gdb.WithContext(ctx).Model(&TaskRun{}).
		Joins("JOIN hosts h ON h.id = task_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Select("task_runs.*, h.name AS hostname, c.name AS hosttarget").
		Where("h.name = ?", host).
		Order("task_runs.finished_at DESC, task_runs.id DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(rows))
	out := make([]TaskStateRecord, 0, len(rows))
	for _, r := range rows {
		key := r.HostTarget + "\x00" + r.HostName + "\x00" + r.Task
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		rec := TaskStateRecord{
			Project:   r.HostTarget,
			Host:      r.HostName,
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
		taskRuns = append(taskRuns, TaskRun{
			RunID: run.ID, HostID: hostID, Task: t.Task, Status: t.Status,
			Diff: t.LastDiff, Error: t.LastError, FinishedAt: run.FinishedAt,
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
