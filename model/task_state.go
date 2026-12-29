package store

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
)

// TaskState is the latest known state of one task on one host. LastRunID is
// nullable: pruning a run clears it (SET NULL), so the row survives its history.
type TaskState struct {
	ID            uint64 `gorm:"primaryKey"`
	HostID        uint64 `gorm:"uniqueIndex:idx_taskstate_host_task"`
	Task          string `gorm:"size:512;uniqueIndex:idx_taskstate_host_task"`
	LastRunID     *uuid.UUID `gorm:"type:uuid"`
	LastRunAt     time.Time
	LastStatus    string
	LastChangedAt *time.Time
	LastDiff      string `gorm:"type:text"`
	LastError     string
	Run           *RunRecord `gorm:"foreignKey:LastRunID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
	Host          *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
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
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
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
