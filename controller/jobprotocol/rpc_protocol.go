// Package jobprotocol defines the master/worker JSON-RPC protocol. It uses
// only the standard library (net/rpc with the net/rpc/jsonrpc codec): no
// schema or generated code.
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
	// Secrets are the names of the secret documents this run declares. Only
	// the names cross the wire: the worker resolves the values from the store
	// and injects them, so secret material never travels master-to-worker.
	Secrets []string `json:"secrets,omitempty"`
	// ExternalFacts makes the worker inject the stored facts of every host
	// of the project into the run under the external_fact variable, keyed
	// by host name, so the playbook can consume another host's facts.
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

// RunReply carries the exit code, structured results and per-host facts. The
// master builds task states only from the structured results, never from any
// captured display output.
type RunReply struct {
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
	// DisplayTail is the tail of the run's captured display output, already
	// redacted by the worker. It explains failures (for example a playbook
	// parser error) that leave no structured task result behind.
	DisplayTail string                     `json:"display_tail,omitempty"`
	Facts       map[string]json.RawMessage `json:"facts,omitempty"`
	Hosts       []HostCounters             `json:"hosts,omitempty"`
	Tasks       []TaskOutcome              `json:"tasks,omitempty"`
	Errors      []store.PlaybookLog        `json:"errors,omitempty"`
}
