package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound is returned by Store lookups when no record has that ID.
var ErrNotFound = errors.New("record not found")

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
	RunID      uuid.UUID `json:"run_id"`
	Project    string    `json:"project"`
	Host       string    `json:"host"`
	Playbook   string    `json:"playbook"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	ExitCode   int       `json:"exit_code"`
	Success    bool      `json:"success"`
	Status     string    `json:"status"`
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
	ID         uint64    `json:"id"`
	RunID      uuid.UUID `json:"run_id"`
	Project    string    `json:"project"`
	Host       string    `json:"host"`
	Task       string    `json:"task"`
	Status     string    `json:"status"`
	Diff       string    `json:"diff,omitempty"`
	Error      string    `json:"error,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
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

// Store persists and queries run history, host state and task change traces.
type Store interface {
	// CreateRun reserves an ID for a run that has not finished yet; callers pass
	// Project and Playbook, the store fills ID and started_at. Idempotent if set.
	CreateRun(ctx context.Context, in *RunRecord) error
	// SaveRun atomically persists one playbook run and updates host state; it is
	// idempotent per run ID, so finalizing a retried job replaces prior results.
	SaveRun(ctx context.Context, in RunInput) error
	// UpdateRun updates the mutable fields of an existing run (state, job ID,
	// result). It returns ErrNotFound for an unknown ID.
	UpdateRun(ctx context.Context, in RunRecord) error
	// DeleteRun removes one run with its per-run host and task rows and clears
	// any task-state link; used for runs whose queue job was never inserted.
	DeleteRun(ctx context.Context, id uuid.UUID) error
	// ListRuns returns up to limit runs, newest first.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// Run returns one run by ID.
	Run(ctx context.Context, id uuid.UUID) (RunRecord, error)
	// ListHosts returns all known hosts.
	ListHosts(ctx context.Context) ([]HostRecord, error)
	// HostRuns returns up to limit of the host's runs (across all projects),
	// newest first.
	HostRuns(ctx context.Context, host string, limit int) ([]HostRunRecord, error)
	// HostChanges returns the host's task change traces (across all projects),
	// most recently changed first.
	HostChanges(ctx context.Context, host string, limit int) ([]TaskStateRecord, error)
	// RunTasks returns every per-task result recorded for one run, in the
	// order the tasks completed during that run.
	RunTasks(ctx context.Context, runID uuid.UUID) ([]TaskRunRecord, error)
	// PruneRuns deletes finished runs of one project per the policy (queued and
	// running are kept), removing their per-run host and task rows as well.
	PruneRuns(ctx context.Context, project string, policy RetentionPolicy) (PruneResult, error)
	// PruneHosts deletes hosts of one project unseen in a recap for delay, with
	// their per-host history rows; returns the number of hosts removed.
	PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error)
	// ProjectID resolves a project name to the ID of its row; it
	// returns ErrNotFound when the project does not exist.
	ProjectID(ctx context.Context, name string) (uint64, error)
	// ListSSHKeys returns the private keys stored for one project, in
	// name order.
	ListSSHKeys(ctx context.Context, projectID uint64) ([]SSHKeyRecord, error)
	// AddSSHKey stores a new private key for a project; it fails with
	// ErrSSHKeyExists when the project already has a key of that name.
	AddSSHKey(ctx context.Context, key SSHKeyRecord) error
	// DeleteSSHKey removes one private key by name from a project; it
	// returns ErrNotFound when the project has no key of that name.
	DeleteSSHKey(ctx context.Context, projectID uint64, name string) error
	// ListSecrets returns the named secrets stored for one project, in name
	// order, with each secret's value list decrypted.
	ListSecrets(ctx context.Context, projectID uint64) ([]SecretRecord, error)
	// Secret returns one secret by name from a project, value list decrypted;
	// ErrNotFound when the project has no secret of that name.
	Secret(ctx context.Context, projectID uint64, name string) (SecretRecord, error)
	// AddSecret stores a new secret for a project; it fails with
	// ErrSecretExists when the project already has a secret of that name.
	AddSecret(ctx context.Context, secret SecretRecord) error
	// UpdateSecret rotates a secret: new values are appended (bounded to the most
	// recent) and non-nil settings replace; ErrNotFound if no such secret.
	UpdateSecret(ctx context.Context, projectID uint64, name string, settings []byte, values []string) (SecretRecord, error)
	// DeleteSecret removes one secret by name from a project; it returns
	// ErrNotFound when the project has no secret of that name.
	DeleteSecret(ctx context.Context, projectID uint64, name string) error
	// ListHostKeys returns all host keys of one project, in host order.
	ListHostKeys(ctx context.Context, projectID uint64) ([]HostKeyRecord, error)
	// SaveHostKey inserts or replaces the host key record of one host in a
	// project.
	SaveHostKey(ctx context.Context, key HostKeyRecord) error
	// ApproveHostKey trusts one outstanding host key, optionally checking its
	// fingerprint; ErrNoPendingHostKey or ErrHostKeyFingerprintMismatch on failure.
	ApproveHostKey(ctx context.Context, projectID uint64, host, fingerprint string) error
	// RejectHostKey removes one outstanding host key.
	RejectHostKey(ctx context.Context, projectID uint64, host string) error
	// Close releases underlying resources.
	Close() error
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

// deref turns a nullable scan column into its zero value when the SQL join
// produced no matching run.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
