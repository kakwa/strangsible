package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// TaskRunResult is one task result of one run, append-only: task_states keeps
// only the latest state per host/task, this table preserves every run's rows.
type TaskRunResult struct {
	ID         uint64 `gorm:"primaryKey"`
	RunID      uuid.UUID `gorm:"type:uuid;index"`
	HostID     uint64
	Task       string `gorm:"size:512"`
	Status     string
	Diff       string `gorm:"type:text"`
	Error      string
	FinishedAt time.Time
	Run        *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host       *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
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

func (d *DB) RunTasks(ctx context.Context, runID uuid.UUID) ([]TaskRunRecord, error) {
	var run RunRecord
	if err := d.gdb.WithContext(ctx).Select("id").First(&run, "id = ?", runID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("run %q: %w", runID, ErrNotFound)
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
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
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
