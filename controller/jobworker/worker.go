// Package jobworker is the worker side of playbook execution: each process
// owns one embedded interpreter and serves playbook runs over JSON-RPC to the
// master's jobmanager.
package jobworker

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/jobprotocol"
	"github.com/kakwa/strangsible/controller/ssh"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Server implements the worker side of the JSON-RPC protocol. It owns the
// embedded Ansible interpreter and the SSH managers.
type Server struct {
	// mu serializes runs: each worker owns exactly one embedded
	// interpreter, and the SSH scope (SetActive) must stay fixed for the
	// whole run, so scope selection and execution are one critical section.
	mu     sync.Mutex
	runner *ansible_playbook_wrapper.Runner
	multi  *ssh.Multi
	// secrets resolves the values of a run's declared secret names; it is nil
	// when the worker has no store, in which case no playbook may declare
	// secrets.
	secrets SecretProvider
	// facts lists the stored hosts and their facts for runs that opt into
	// external facts; it is nil when the worker has no store, in which case
	// no playbook may request external facts.
	facts ExternalFactsProvider
	// scratch is the worker's private directory, where the per-run secrets
	// file is created and removed.
	scratch string
	// refresh re-resolves the worker's projects and swaps in SSH managers
	// for playbooks that appeared after startup (e.g. a .strangsible.yml that
	// arrived via a git sync while this process was starting). It is nil
	// when the worker cannot rebuild its transport, in which case a run
	// for an unknown scope fails instead of being healed.
	refresh func() error
	logger  *zap.SugaredLogger
}

// NewServer returns the worker service backed by the given runner. multi may
// be nil when no playbook uses the Go-managed SSH transport. secrets may be
// nil when the worker has no store; scratch is the worker's private directory
// (used for the per-run secrets file) and may be empty when the system temp
// dir is used.
func NewServer(runner *ansible_playbook_wrapper.Runner, multi *ssh.Multi, secrets SecretProvider, scratch string, logger *zap.Logger) *Server {
	if scratch == "" {
		scratch = os.TempDir()
	}
	// The runner chdirs into the playbook's directory before invoking
	// ansible, so the per-run secrets file is referenced from there. It must
	// therefore be addressed by an absolute path, otherwise the relative
	// scratch path resolves against the playbook directory and is not found.
	if abs, err := filepath.Abs(scratch); err == nil {
		scratch = abs
	}
	return &Server{
		runner:  runner,
		multi:   multi,
		secrets: secrets,
		scratch: scratch,
		logger:  logging.WithComponent(logger, logging.ComponentWorker),
	}
}

// WithExternalFacts sets the provider that resolves a run's external facts
// (the stored facts of every project host). It is a setter rather than a
// NewServer parameter because most workers never serve a run that needs it;
// with no provider a run that requests external facts fails, like a run that
// declares secrets on a worker without a store.
func (s *Server) WithExternalFacts(p ExternalFactsProvider) *Server {
	s.facts = p
	return s
}

// WithRefresh sets the callback that re-resolves the worker's projects and
// rebuilds its SSH managers. It is invoked once, transparently, when a run
// arrives for a scope the worker does not know — typically a playbook whose
// .strangsible.yml was synced into the checkout after this worker started.
func (s *Server) WithRefresh(refresh func() error) *Server {
	s.refresh = refresh
	return s
}

// RunPlaybook executes one playbook and returns its exit code, structured
// results and per-host facts. net/rpc runs each call in its own goroutine;
// the mutex keeps runs on this worker from overlapping.
func (s *Server) RunPlaybook(req RunArgs) RunReply {
	s.mu.Lock()
	defer s.mu.Unlock()

	args, anon, cleanup, err := s.injectSecrets(req)
	defer cleanup()
	if err != nil {
		s.logger.Errorw("worker secret injection failed",
			"working_dir", req.WorkingDir,
			"secrets", req.Secrets,
			"error", err,
		)
		return RunReply{Error: err.Error()}
	}

	if req.ExternalFacts {
		var factsCleanup func()
		args, factsCleanup, err = s.injectExternalFacts(req, args)
		if factsCleanup != nil {
			defer factsCleanup()
		}
		if err != nil {
			s.logger.Errorw("worker external facts injection failed",
				"working_dir", req.WorkingDir,
				"project", req.Project,
				"error", err,
			)
			return RunReply{Error: err.Error()}
		}
	}

	s.logger.Infow("worker running playbook",
		"working_dir", req.WorkingDir,
		"scope", req.Scope,
		"args", args,
	)

	// The bridge carries no scope information, so point the SSH dispatcher
	// at this job's manager for the duration of the run.
	if s.multi != nil {
		if req.Scope != "" {
			if err := s.multi.SetActive(req.Scope); err != nil {
				// The scope may name a playbook that appeared after this
				// worker started (its .strangsible.yml arrived via a git sync
				// while the process was coming up). Re-resolve the projects
				// and rebuild the managers once before giving up.
				if s.refresh == nil {
					s.logger.Errorw("worker SSH scope failed",
						"scope", req.Scope, "error", err)
					return RunReply{Error: err.Error()}
				}
				s.logger.Warnw("worker SSH scope unknown; refreshing projects",
					"scope", req.Scope, "error", err)
				if rerr := s.refresh(); rerr != nil {
					s.logger.Errorw("worker project refresh failed",
						"scope", req.Scope, "error", rerr)
					return RunReply{Error: err.Error()}
				}
				if err := s.multi.SetActive(req.Scope); err != nil {
					s.logger.Errorw("worker SSH scope failed",
						"scope", req.Scope, "error", err)
					return RunReply{Error: err.Error()}
				}
			}
		} else {
			s.multi.ClearActive()
		}
	}

	result, err := s.runner.RunDir(req.WorkingDir, args...)
	redactResult(&result, anon)
	reply := RunReply{
		ExitCode:    result.ExitCode,
		Error:       redactString(anon, errorString(err)),
		DisplayTail: result.DisplayTail,
		Facts:       result.Facts,
		Errors:      result.Errors,
	}
	for _, h := range result.Hosts {
		reply.Hosts = append(reply.Hosts, jobprotocol.HostCounters{Host: h.Host, TaskCounters: h.TaskCounters})
	}
	for _, ts := range result.Tasks {
		reply.Tasks = append(reply.Tasks, jobprotocol.TaskOutcome{
			Task: ts.Task, Host: ts.Host, Status: ts.Status, Diff: ts.Diff, Error: ts.Error,
		})
	}

	fields := []any{
		"working_dir", req.WorkingDir,
		"exit_code", reply.ExitCode,
		"hosts", len(reply.Hosts),
		"tasks", len(reply.Tasks),
	}
	if reply.Error != "" {
		fields = append(fields, "error", reply.Error)
	}
	if reply.Error != "" || reply.ExitCode != 0 {
		if reply.DisplayTail != "" {
			fields = append(fields, "display_tail", reply.DisplayTail)
		}
		s.logger.Errorw("worker playbook failed", fields...)
	} else {
		s.logger.Infow("worker playbook finished", fields...)
	}
	return reply
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
