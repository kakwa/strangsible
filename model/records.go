package store

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound is returned by Store lookups when no record has that ID.
var ErrNotFound = errors.New("record not found")

// ErrManagedByConfig is returned when a mutation attempts to edit or delete a
// resource that is managed by a configuration file.
var ErrManagedByConfig = errors.New("resource is managed by configuration file")

// Run states recorded while a run is in flight. Records without a state are
// completed runs from earlier versions.
const (
	RunStateQueued    = "queued"
	RunStateRunning   = "running"
	RunStateCompleted = "completed"
	RunStateCancelled = "cancelled"
)

// HostRecord is a host's current state, scoped to the project it appears in.
type HostRecord struct {
	Project      string     `json:"project"`
	Name         string     `json:"name"`
	IP           string     `json:"ip,omitempty"`
	User         string     `json:"user,omitempty"`
	Groups       []string   `json:"groups,omitempty"`
	FirstSeenAt  time.Time  `json:"first_seen_at"`
	LastSeenAt   time.Time  `json:"last_seen_at"`
	LastRunAt    time.Time  `json:"last_run_at"`
	LastStatus   string     `json:"last_status"` // ok | changed | failed | unreachable | ""
	LastChangeAt *time.Time `json:"last_change_at,omitempty"`
	// Facts is the latest ansible_facts blob collected for this host. It is
	// replaced only by a later run that actually returned facts.
	Facts json.RawMessage `json:"facts,omitempty"`
	// LastRun is the newest recap line for this host across playbooks; LastRuns
	// keeps the newest per playbook so clients avoid a run lookup per host.
	LastRun  *HostRunRecord           `json:"last_run,omitempty"`
	LastRuns map[string]HostRunRecord `json:"last_runs,omitempty"`
}

// TaskCounters holds the seven recap counters stored on host_runs.
type TaskCounters struct {
	Ok          int `gorm:"column:ok" json:"ok"`
	Changed     int `gorm:"column:changed" json:"changed"`
	Failed      int `gorm:"column:failed" json:"failed"`
	Unreachable int `gorm:"column:unreachable" json:"unreachable"`
	Skipped     int `gorm:"column:skipped" json:"skipped"`
	Rescued     int `gorm:"column:rescued" json:"rescued"`
	Ignored     int `gorm:"column:ignored" json:"ignored"`
}

// HostRunRecord is a host's recap line for one run, joined with the run. The
// seven recap counters are the shared TaskCounters.
type HostRunRecord struct {
	RunID      uuid.UUID `gorm:"column:run_id" json:"run_id"`
	Project    string    `gorm:"column:project" json:"project"`
	Host       string    `gorm:"column:host" json:"host"`
	Playbook   string    `gorm:"column:playbook" json:"playbook"`
	StartedAt  time.Time `gorm:"column:started_at" json:"started_at"`
	DurationMS int64     `gorm:"column:duration_ms" json:"duration_ms"`
	ExitCode   int       `gorm:"column:exit_code" json:"exit_code"`
	Success    bool      `gorm:"column:success" json:"success"`
	Status     string    `gorm:"column:status" json:"status"`
	TaskCounters
}

// TaskStateRecord is the latest known state of one task on one host.
type TaskStateRecord struct {
	Project       string     `json:"project"`
	Host          string     `json:"host"`
	Task          string     `json:"task"`
	Status        string     `json:"status"`
	LastRunID     uuid.UUID  `json:"last_run_id"`
	LastRunAt     time.Time  `json:"last_run_at"`
	LastChangedAt *time.Time `json:"last_changed_at,omitempty"`
	LastDiff      string     `json:"last_diff,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

// TaskRunRecord is one task result from one run, append-only: unlike
// TaskStateRecord (the latest state), every run keeps its own result rows.
type TaskRunRecord struct {
	ID         uint64    `gorm:"column:id" json:"id"`
	RunID      uuid.UUID `gorm:"column:run_id" json:"run_id"`
	Project    string    `gorm:"column:project" json:"project"`
	Host       string    `gorm:"column:host" json:"host"`
	Task       string    `gorm:"column:task" json:"task"`
	Status     string    `gorm:"column:status" json:"status"`
	Diff       string    `gorm:"column:diff" json:"diff,omitempty"`
	Error      string    `gorm:"column:error" json:"error,omitempty"`
	FinishedAt time.Time `gorm:"column:finished_at" json:"finished_at"`
}

// PlaybookLog is one message emitted for a run outside a host task: a play
// banner, warning or host-less error. Carried on Result and RPC, not persisted.
type PlaybookLog struct {
	// Event names the source of the message, e.g. play_start, warning, error.
	Event string `json:"event,omitempty"`
	// Message is the text Ansible emitted for this event.
	Message string `json:"message"`
}

// RunInput is everything a Store needs to persist one playbook run.
type RunInput struct {
	// Run is the run to insert.
	Run RunRecord
	// Hosts are the per-host recap lines of this run.
	Hosts []HostRunRecord
	// Tasks are the per-(host, task) results observed in this run; stores update
	// their latest-state view from these and append one history row per result.
	Tasks []TaskStateRecord
	// TasksRecorded indicates that this run's task results were already
	// persisted incrementally via RecordTaskRun; SaveRun keeps those rows
	// intact instead of clearing and re-inserting task_runs.
	TasksRecorded bool
	// Facts maps each host to its latest ansible_facts blob from this run.
	// Hosts without facts keep whatever was stored by earlier runs.
	Facts map[string]json.RawMessage
}

// RetentionPolicy: MaxAge purges finished runs older than the duration, MaxCount
// keeps the newest N; zero or negative disables a rule (both off = no retention).
type RetentionPolicy struct {
	MaxAge   time.Duration
	MaxCount int
}

// Enabled reports whether either retention rule is configured.
func (p RetentionPolicy) Enabled() bool {
	return p.MaxAge > 0 || p.MaxCount > 0
}

// PruneResult counts the rows removed by one retention pass.
type PruneResult struct {
	Runs        int64
	HostRuns    int64
	TaskResults int64
}

// jsonBytes marshals a value for a jsonb column, degrading to null on the
// (impossible) marshal failure instead of aborting the write.
func jsonBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}
