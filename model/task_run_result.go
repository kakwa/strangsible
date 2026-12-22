package store

import "time"

// TaskRunResult is one task result of one run, append-only: task_states keeps
// only the latest state per host/task, this table preserves every run's rows.
type TaskRunResult struct {
	ID         uint64 `gorm:"primaryKey"`
	RunID      uint64 `gorm:"index"`
	HostID     uint64
	Task       string `gorm:"size:512"`
	Status     string
	Diff       string `gorm:"type:text"`
	Error      string
	FinishedAt time.Time
	Run        *RunRecord `gorm:"foreignKey:RunID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host       *Host      `gorm:"foreignKey:HostID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}
