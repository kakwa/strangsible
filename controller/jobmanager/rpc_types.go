package jobmanager

import "github.com/kakwa/strangsible/controller/jobprotocol"

// The RPC message types are shared with the worker side of the connection.
type (
	PingArgs     = jobprotocol.PingArgs
	PingReply    = jobprotocol.PingReply
	RunArgs      = jobprotocol.RunArgs
	RunReply     = jobprotocol.RunReply
	HostCounters = jobprotocol.HostCounters
	TaskOutcome  = jobprotocol.TaskOutcome
)

const (
	serviceName = jobprotocol.ServiceName
	pingMethod  = serviceName + ".Ping"
	runMethod   = serviceName + ".RunPlaybook"
)
