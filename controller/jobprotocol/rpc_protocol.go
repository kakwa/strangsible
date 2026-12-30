// Package jobprotocol defines the master/worker JSON-RPC protocol using only the standard library (net/rpc with
// jsonrpc): no schema or generated code.
package jobprotocol

import (
	"encoding/json"

	"github.com/kakwa/strangsible/model"
)

// ServiceName is the net/rpc service name both sides register and call.
const ServiceName = "Worker"

// PingArgs and PingReply are the request/response of the liveness method.
type PingArgs struct{}

type PingReply struct {
	OK bool `json:"ok"`
}

// RunArgs carries one playbook dispatch.
type RunArgs struct {
	Project    string   `json:"project,omitempty"`
	Scope      string   `json:"scope,omitempty"`
	WorkingDir string   `json:"working_dir"`
	Args       []string `json:"args,omitempty"`
	// ExternalFacts makes the worker inject the stored facts of every project host into the run under the
	// external_fact variable, keyed by host name, for the playbook to consume.
	ExternalFacts bool `json:"external_facts,omitempty"`
}

// TaskOutcome is the wire form of one task result on one host.
type TaskOutcome struct {
	Task   string `json:"task"`
	Host   string `json:"host"`
	Status string `json:"status"`
	Diff   string `json:"diff,omitempty"`
	Error  string `json:"error,omitempty"`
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
