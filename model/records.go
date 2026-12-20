package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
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
	// LastRun is the newest recap line for this host, across all playbooks.
	// LastRuns keeps the newest line per playbook so a client can select a
	// playbook without one run lookup per host.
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
	RunID      uint64    `json:"run_id"`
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
	LastRunID     uint64     `json:"last_run_id"`
	LastRunAt     time.Time  `json:"last_run_at"`
	LastChangedAt *time.Time `json:"last_changed_at,omitempty"`
	LastDiff      string     `json:"last_diff,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}

// TaskRunRecord is one task result from one run. Unlike TaskStateRecord (the
// latest state of a host/task), these rows are append-only: every run keeps
// its own result, including repeated task names and diffs/errors.
type TaskRunRecord struct {
	ID         uint64    `json:"id"`
	RunID      uint64    `json:"run_id"`
	Project    string    `json:"project"`
	Host       string    `json:"host"`
	Task       string    `json:"task"`
	Status     string    `json:"status"`
	Diff       string    `json:"diff,omitempty"`
	Error      string    `json:"error,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
}

// RunInput is everything a Store needs to persist one playbook run.
type RunInput struct {
	// Run is the run to insert.
	Run RunRecord
	// Hosts are the per-host recap lines of this run.
	Hosts []HostRunRecord
	// Tasks are the per-(host, task) results observed in this run. Stores
	// update their latest-state view from these and append one history row
	// per result.
	Tasks []TaskStateRecord
	// Facts maps each host to its latest ansible_facts blob from this run.
	// Hosts without facts keep whatever was stored by earlier runs.
	Facts map[string]json.RawMessage
}

// RetentionPolicy describes which finished runs of one project may be
// purged. MaxAge deletes runs older than the duration; MaxCount keeps only
// the newest N runs. A zero or negative field is the never-clean sentinel
// and disables that rule; with both rules disabled, retention for the
// project is off.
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
	// CreateRun reserves an ID for a run that has not finished yet. Callers
	// pass a record with Project and Playbook set; the store fills in ID and
	// started_at. It is idempotent when ID is already set.
	CreateRun(ctx context.Context, in *RunRecord) error
	// SaveRun atomically persists one playbook run and updates host state. It
	// is idempotent for a run ID: finalizing a retried job replaces the
	// results recorded by its previous attempt.
	SaveRun(ctx context.Context, in RunInput) error
	// UpdateRun updates the mutable fields of an existing run (state, job ID,
	// result). It returns ErrNotFound for an unknown ID.
	UpdateRun(ctx context.Context, in RunRecord) error
	// DeleteRun removes one run together with its per-run host and task rows
	// and clears any task-state link to it. It is used to drop a run record
	// whose queue job was never inserted (a rejected trigger). It returns
	// ErrNotFound for an unknown ID.
	DeleteRun(ctx context.Context, id uint64) error
	// ListRuns returns up to limit runs, newest first.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// Run returns one run by ID.
	Run(ctx context.Context, id uint64) (RunRecord, error)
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
	RunTasks(ctx context.Context, runID uint64) ([]TaskRunRecord, error)
	// PruneRuns deletes finished runs of one project according to the
	// policy. Queued and running runs are never removed. It also removes the
	// per-run host and task rows that would otherwise become orphans.
	PruneRuns(ctx context.Context, project string, policy RetentionPolicy) (PruneResult, error)
	// PruneHosts deletes hosts of one project that have not been seen in
	// a playbook recap for delay. It returns the number of hosts removed and
	// deletes their per-host history rows with them.
	PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error)
	// ProjectID resolves a project name to the ID of its row; it
	// returns ErrNotFound when the project does not exist.
	ProjectID(ctx context.Context, name string) (uint64, error)
	// ProjectName resolves a project ID to its name; it returns ErrNotFound
	// when no project has that ID.
	ProjectName(ctx context.Context, projectID uint64) (string, error)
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
	// order.
	ListSecrets(ctx context.Context, projectID uint64) ([]SecretRecord, error)
	// Secret returns one secret by name from a project; it returns
	// ErrNotFound when the project has no secret of that name.
	Secret(ctx context.Context, projectID uint64, name string) (SecretRecord, error)
	// AddSecret stores a new secret for a project; it fails with
	// ErrSecretExists when the project already has a secret of that name.
	AddSecret(ctx context.Context, secret SecretRecord) error
	// UpdateSecret replaces the value of an existing internal secret. It
	// returns ErrNotFound when the project has no secret of that name and
	// ErrVaultSecretManagedExternally when the secret is vault-type.
	UpdateSecret(ctx context.Context, projectID uint64, name, value string) (SecretRecord, error)
	// UpdateSecretPath replaces the KV path of an existing vault-type
	// secret. It returns ErrNotFound when the project has no secret of that
	// name and ErrVaultSecretManagedExternally when the secret is not
	// vault-type.
	UpdateSecretPath(ctx context.Context, projectID uint64, name, path string) (SecretRecord, error)
	// DeleteSecret removes one secret by name from a project; it returns
	// ErrNotFound when the project has no secret of that name.
	DeleteSecret(ctx context.Context, projectID uint64, name string) error
	// ReadSecret returns the current value of a secret and the UUID of the
	// current version ("" for a secret that has never been versioned), and
	// records the read against the secret's metadata. It returns ErrNotFound
	// when the project has no secret of that name and
	// ErrVaultSecretManagedExternally when the secret is vault-type, whose
	// value lives in Vault and has no version metadata.
	ReadSecret(ctx context.Context, projectID uint64, name string) (string, string, error)
	// SecretSetting returns the parsed rotation/generation setting of a
	// secret and found=false when it has none (a manually managed secret that
	// is never rotated).
	SecretSetting(ctx context.Context, projectID uint64, name string) (*Setting, bool, error)
	// SecretMetadata returns the parsed version metadata of a secret and
	// found=false when it has none.
	SecretMetadata(ctx context.Context, projectID uint64, name string) (*SecretMetadata, bool, error)
	// SetSecretSetting stores or replaces the rotation/generation setting of
	// a secret. It seeds the version metadata when the secret was stored
	// before it was versioned. The secret must already exist.
	SetSecretSetting(ctx context.Context, projectID uint64, name string, s Setting) error
	// VersionOf resolves a version UUID to the secret it belongs to; it
	// returns ErrNotFound when the UUID was never indexed.
	VersionOf(ctx context.Context, versionUUID string) (projectID uint64, name string, err error)
	// Tick records one usage report for a version by its UUID. The UUID is a
	// handle, not a credential: the caller must be authenticated. It returns
	// ErrNotFound for a version that was never indexed.
	Tick(ctx context.Context, versionUUID, client string) (TickResult, error)
	// RotateSecret performs one rotation of a versioned secret, generating a
	// new value (or using opts.Value) and shifting the version history
	// according to the secret's rotation setting. It returns
	// ErrNoRotationSetting for a secret without a __setting__ companion.
	RotateSecret(ctx context.Context, projectID uint64, name string, opts RotateOptions) (RotateResult, error)
	// ListDueRotations returns every versioned secret whose next scheduled
	// rotation has come due, across all projects.
	ListDueRotations(ctx context.Context, now time.Time) ([]DueRotation, error)
	// CheckSilence returns the versioned secrets that have had no read or
	// tick for their own rotation.silence window, across all projects.
	// Only secrets with a positive silence window are considered. Silence
	// only alerts; it never rotates.
	CheckSilence(ctx context.Context, now time.Time) ([]SilentSecret, error)
	// ListHostKeys returns all host keys of one project, in host order.
	ListHostKeys(ctx context.Context, projectID uint64) ([]HostKeyRecord, error)
	// SaveHostKey inserts or replaces the host key record of one host in a
	// project.
	SaveHostKey(ctx context.Context, key HostKeyRecord) error
	// ApproveHostKey trusts one outstanding host key, optionally checking
	// its fingerprint. It returns ErrNoPendingHostKey or
	// ErrHostKeyFingerprintMismatch when the decision cannot be made.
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
