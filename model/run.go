package store

import "time"

// RunRecord is one playbook execution. It is both the row of the aggregate
// runs table and the record the Store exposes; the aggregate is kept for the
// run listing APIs. Per-host results live in host_runs and the ordered per-run
// task outcomes in task_run_results.
type RunRecord struct {
	ID uint64 `gorm:"primaryKey" json:"id"`
	// ProjectID links the run to its project so deleting a project
	// removes its run history with it. It is filled in by CreateRun and
	// SaveRun through ensureProject. ProjectRef is the associated row.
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
	// UnreachableHosts counts the hosts of this run that ansible could not
	// reach at all (unreachable recap lines). Ansible exits 4 for them, so
	// they are never part of a successful run, but they are not failed
	// hosts either: the connection failed before any task could run.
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
	// ErrorMessage explains why the run failed, including the tail of the
	// captured Ansible output when available. It is empty for successful
	// runs and survives the run's per-task rows, so a failure that produced
	// no task result (e.g. a playbook parser error) is still diagnosable.
	ErrorMessage string `gorm:"column:error_message;type:text" json:"error,omitempty"`
}

func (RunRecord) TableName() string { return "runs" }
