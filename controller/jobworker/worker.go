// Package jobworker is the worker side of playbook execution: each process owns one embedded interpreter and serves
// playbook runs over JSON-RPC to the master's jobmanager.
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
	// mu serializes runs: each worker owns exactly one embedded interpreter, and the SSH scope (SetActive) must stay
	// fixed for the whole run, so scope selection and execution are one critical section.
	mu     sync.Mutex
	runner *ansible_playbook_wrapper.Runner
	multi  *ssh.Multi
	// facts lists the stored hosts and their facts for runs opting into external facts; nil when the worker has no
	// store, in which case no playbook may request external facts.
	facts ExternalFactsProvider
	// scratch is the worker's private directory, where the per-run extra
	// files (such as the external facts file) are created and removed.
	scratch string
	// refresh re-resolves projects and swaps in SSH managers for playbooks that appeared after startup (e.g. via a git
	// sync); nil when the transport cannot be rebuilt, so unknown-scope runs then fail instead of being healed.
	refresh func() error
	logger  *zap.SugaredLogger
}

// NewServer returns the worker service backed by the given runner; multi may be nil when no playbook uses the
// Go-managed SSH transport. scratch is the worker's private per-run directory and may be empty (system temp dir).
func NewServer(runner *ansible_playbook_wrapper.Runner, multi *ssh.Multi, scratch string, logger *zap.Logger) *Server {
	if scratch == "" {
		scratch = os.TempDir()
	}
	// The runner chdirs into the playbook's directory before invoking ansible, so per-run extra files must be
	// addressed by an absolute path; a relative scratch path would resolve against the playbook directory.
	if abs, err := filepath.Abs(scratch); err == nil {
		scratch = abs
	}
	return &Server{
		runner:  runner,
		multi:   multi,
		scratch: scratch,
		logger:  logging.WithComponent(logger, logging.ComponentWorker),
	}
}

// WithExternalFacts sets the provider resolving a run's external facts (the stored facts of every project host); it is
// a setter because most workers never need it, and without a provider runs requesting external facts fail.
func (s *Server) WithExternalFacts(p ExternalFactsProvider) *Server {
	s.facts = p
	return s
}

// WithRefresh sets the callback re-resolving the worker's projects and rebuilding its SSH managers; it is invoked once,
// transparently, when a run arrives for an unknown scope — typically a playbook synced in after this worker started.
func (s *Server) WithRefresh(refresh func() error) *Server {
	s.refresh = refresh
	return s
}

// RunPlaybook executes one playbook, returning its exit code, structured results and per-host facts. net/rpc runs
// each call in its own goroutine; the mutex keeps runs on this worker from overlapping.
func (s *Server) RunPlaybook(req jobprotocol.RunArgs) jobprotocol.RunReply {
	s.mu.Lock()
	defer s.mu.Unlock()

	args := req.Args

	// The strangsible_secret lookup resolves secrets per project; the embedded
	// interpreter cannot see per-run environment, so the project rides along as
	// an extra var. Project names are name-safe ([A-Za-z0-9._-]), so the
	// key=value form needs no quoting.
	if req.Project != "" {
		args = append(append([]string{}, args...), "--extra-vars", "strangsible_project="+req.Project)
	}

	if req.ExternalFacts {
		var factsCleanup func()
		var err error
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
			return jobprotocol.RunReply{Error: err.Error()}
		}
	}

	s.logger.Infow("worker running playbook",
		"working_dir", req.WorkingDir,
		"scope", req.Scope,
		"args", args,
	)

	// The bridge carries no scope information, so point the SSH dispatcher
	// at this job's manager for the duration of the run.
	if err := s.selectScope(req.Scope); err != nil {
		return jobprotocol.RunReply{Error: err.Error()}
	}

	result, err := s.runner.RunDir(req.WorkingDir, args...)
	reply := jobprotocol.RunReply{
		ExitCode:    result.ExitCode,
		Error:       errorString(err),
		DisplayTail: result.DisplayTail,
		Facts:       result.Facts,
		Errors:      result.Errors,
		Hosts:       result.Hosts,
		Tasks:       result.Tasks,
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

// selectScope points the SSH dispatcher at this job's manager for the run's duration. An unknown scope may name a
// playbook that arrived via git sync during startup, so refresh once before giving up; called with s.mu held.
func (s *Server) selectScope(scope string) error {
	if s.multi == nil {
		return nil
	}
	if scope == "" {
		s.multi.ClearActive()
		return nil
	}
	err := s.multi.SetActive(scope)
	if err == nil {
		return nil
	}
	if s.refresh == nil {
		s.logger.Errorw("worker SSH scope failed", "scope", scope, "error", err)
		return err
	}
	s.logger.Warnw("worker SSH scope unknown; refreshing projects",
		"scope", scope, "error", err)
	if rerr := s.refresh(); rerr != nil {
		s.logger.Errorw("worker project refresh failed", "scope", scope, "error", rerr)
		return err
	}
	if err := s.multi.SetActive(scope); err != nil {
		s.logger.Errorw("worker SSH scope failed", "scope", scope, "error", err)
		return err
	}
	return nil
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
