package store

import (
	"context"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// HostRun is a host's recap line for one run, joined with the run in the
// query APIs. The seven recap counters are held via TaskCounters.
type HostRun struct {
	RunID  uuid.UUID  `gorm:"type:uuid;primaryKey"`
	HostID uint64     `gorm:"primaryKey"`
	Run    *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host   *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Status string
	TaskCounters
}

func (d *DB) hostRunsQuery(ctx context.Context) *gorm.DB {
	return d.gdb.WithContext(ctx).Model(&HostRun{}).
		Joins("JOIN hosts h ON h.id = host_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Joins("JOIN playbook_runs r ON r.id = host_runs.run_id").
		Select("host_runs.*, c.name AS project, h.name AS host, r.playbook, r.started_at, r.duration_ms, r.exit_code, r.success").
		Order("r.id DESC")
}

func (d *DB) HostRuns(ctx context.Context, host string, limit int) ([]HostRunRecord, error) {
	q := d.hostRunsQuery(ctx).Where("h.name = ?", host)
	if limit > 0 {
		q = q.Limit(limit)
	}
	out := []HostRunRecord{}
	if err := q.Scan(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}
