// Package protocol defines the master/worker streaming protocol over the
// worker's unix socket using only the standard library (net/http + NDJSON).
package protocol

import (
	"encoding/json"
	"time"

	"github.com/kakwa/strangsible/model"
)

// PingArgs and PingReply are the request/response of the liveness endpoint.
type PingArgs struct{}

type PingReply struct {
	OK bool `json:"ok"`
}

// RunArgs carries one playbook dispatch.
type RunArgs struct {
	Project    string            `json:"project,omitempty"`
	Scope      string            `json:"scope,omitempty"`
	WorkingDir string            `json:"working_dir"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	// ExternalFacts makes the worker inject the stored facts of every project host into the run under the
	// external_fact variable, keyed by host name, for the playbook to consume.
	ExternalFacts bool `json:"external_facts,omitempty"`
}

// TaskOutcome is the wire form of one task result on one host.
type TaskOutcome struct {
	Task       string    `json:"task"`
	Host       string    `json:"host"`
	Status     string    `json:"status"`
	Diff       string    `json:"diff,omitempty"`
	Error      string    `json:"error,omitempty"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}

// HostCounters is the wire form of one host's recap counters.
type HostCounters struct {
	Host string `json:"host"`
	store.TaskCounters
}

// Result is a playbook run's outcome: ExitCode from the process, Hosts/Tasks/
// Errors/Facts from callback objects, DisplayTail for diagnosing failures.
type Result struct {
	ExitCode int `json:"exit_code"`
	// DisplayTail is the redacted tail of the run's captured display output; it explains failures (e.g. a playbook
	// parser error) that leave no structured task result behind.
	DisplayTail string                     `json:"display_tail,omitempty"`
	Facts       map[string]json.RawMessage `json:"facts,omitempty"`
	Hosts       []HostCounters             `json:"hosts,omitempty"`
	Tasks       []TaskOutcome              `json:"tasks,omitempty"`
	Errors      []store.PlaybookLog        `json:"errors,omitempty"`
}

// RunReply carries the playbook Result plus any worker-side execution error.
type RunReply struct {
	Result
	Error string `json:"error,omitempty"`
}

// StreamEvent types emitted as newline-delimited JSON during a playbook run.
const (
	EventTaskStart = "task_start"
	EventTask      = "task"
	EventResult    = "result"
)

// TaskStart reports that Ansible has begun running a task (before per-host
// outcomes are known).
type TaskStart struct {
	Task      string    `json:"task"`
	StartedAt time.Time `json:"started_at,omitempty"`
}

// StreamEvent is one NDJSON frame sent from worker to master during a run:
// zero or more "task_start" and "task" events as tasks run, followed by one
// "result" frame.
type StreamEvent struct {
	Type      string       `json:"type"`
	TaskStart *TaskStart   `json:"task_start,omitempty"`
	Task      *TaskOutcome `json:"task,omitempty"`
	Reply     *RunReply    `json:"reply,omitempty"`
}
