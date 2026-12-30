package store

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// HostRun is a host's recap line for one run, joined with the run in the
// query APIs. The seven recap counters are held via TaskCounters.
// query APIs. The seven recap counters are held via TaskCounters.
type HostRun struct {
	RunID  uuid.UUID  `gorm:"type:uuid;primaryKey"`
	HostID uint64     `gorm:"primaryKey"`
	Run    *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host   *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Status string
	TaskCounters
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
	// host_runs is keyed by (run_id, host_id): a host name has at most one
	// row per run; a plain SELECT (not DISTINCT ON) is portable to SQLite.
	q := d.gdb.WithContext(ctx).Model(&HostRun{}).
		Joins("JOIN hosts h ON h.id = host_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Joins("JOIN playbook_runs r ON r.id = host_runs.run_id").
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
