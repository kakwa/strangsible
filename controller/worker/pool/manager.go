// Package pool is the master side of playbook execution: it spawns a fresh
// short-lived worker child process for each playbook run (running worker/server)
// and talks to it over HTTP/NDJSON on a private unix socket.
package pool

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kakwa/strangsible/controller/worker/protocol"
	"github.com/kakwa/strangsible/controller/worker/sandbox"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

const workerShutdownTimeout = 5 * time.Second

// ManagerOption customises a worker pool at construction time.
type ManagerOption func(*Manager)

// WithProjects restricts the manager to the named projects; without it (or with
// an empty list) any project is accepted.
func WithProjects(names []string) ManagerOption {
	return func(m *Manager) { m.projects = names }
}

// WithSandbox applies a Landlock manifest (keyed by project name) to each worker
// process; workers for a project without a manifest are rejected.
func WithSandbox(manifests map[string]sandbox.Manifest) ManagerOption {
	return func(m *Manager) { m.sandbox = manifests }
}

// WithWorkdir places worker sockets, sandbox manifests and per-run scratch
// directories under dir; without it, under a "workdir" subdirectory of the
// server configuration file's directory.
func WithWorkdir(dir string) ManagerOption {
	return func(m *Manager) { m.workdir = dir }
}

// WithWorkerEnv registers a function returning the extra environment handed to
// each project's worker at spawn time (keyed by project name). The master uses
// it to hand every worker a machine token scoped to its own project.
func WithWorkerEnv(envFor func(project string) map[string]string) ManagerOption {
	return func(m *Manager) { m.envFor = envFor }
}

// Manager spawns a short-lived worker child process for each RunPlaybook call,
// bounded by a concurrency limit, and tears down the process and its temporary
// directories as soon as the run completes or is canceled.
type Manager struct {
	binPath       string
	serverConfig  string
	projectConfig string
	logger        *zap.SugaredLogger

	mu       sync.Mutex
	stopping bool
	stopCh   chan struct{}
	active   map[int]*exec.Cmd

	sem    chan struct{} // bounds concurrent worker processes
	nextID atomic.Int64

	sandbox  map[string]sandbox.Manifest            // nil when sandboxing is disabled
	projects []string                               // allowed projects; empty allows any project
	workdir  string                                 // base for sockets, manifests, scratch and runtime dirs
	envFor   func(project string) map[string]string // extra worker environment per project (WithWorkerEnv)

	base string         // resolved workdir base (m.workdir or its default)
	dir  string         // per-instance subdirectory holding per-run sockets, manifests and scratch
	wg   sync.WaitGroup // in-flight RunPlaybook calls
}

// NewManager prepares a worker manager that spawns up to count concurrent
// short-lived worker processes (binPath worker ...) on demand.
func NewManager(_ context.Context, binPath, serverConfig, projectConfig string, count int, logger *zap.Logger, opts ...ManagerOption) (*Manager, error) {
	if count <= 0 {
		count = 1
	}
	m := &Manager{
		binPath:       binPath,
		serverConfig:  serverConfig,
		projectConfig: projectConfig,
		logger:        logging.WithComponent(logger, logging.ComponentWorkerManager),
		stopCh:        make(chan struct{}),
		active:        make(map[int]*exec.Cmd),
		sem:           make(chan struct{}, count),
	}
	for _, opt := range opts {
		opt(m)
	}

	if m.sandbox != nil && len(m.projects) > 0 {
		for _, name := range m.projects {
			if _, ok := m.sandbox[name]; !ok {
				return nil, fmt.Errorf("no sandbox manifest for project %q", name)
			}
		}
	}

	base := m.workdir
	if base == "" {
		base = filepath.Join(filepath.Dir(serverConfig), "workdir")
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("create workdir %q: %w", base, err)
	}
	m.base = base
	// The instance directory holds per-run sockets, sandbox manifests and scratch directories. Its name stays short:
	// unix socket paths cap at 108 bytes, and a sandboxed worker's socket sits two levels below this directory.
	dir, err := os.MkdirTemp(base, "w-")
	if err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	m.dir = dir
	return m, nil
}

// slotManifest clones the project's base policy, adding this worker's private scratch and runtime directories; the
// unix socket lives inside the scratch directory, so granting it exposes no other worker's scratch or socket.
func (m *Manager) slotManifest(name, scratch, runtimeDir string) (sandbox.Manifest, error) {
	base := m.sandbox[name]
	for _, dir := range []string{scratch, filepath.Join(scratch, "tmp"), filepath.Join(scratch, "home"), filepath.Join(scratch, "cache")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return base, fmt.Errorf("create sandbox scratch dir %q: %w", dir, err)
		}
	}
	rules := []sandbox.Rule{
		{Path: scratch, Mode: sandbox.ModeRW, Kind: sandbox.KindDir, Refer: true, ResolveUnix: true},
	}
	if runtimeDir != "" {
		rules = append(rules, sandbox.Rule{Path: runtimeDir, Mode: sandbox.ModeRW, Kind: sandbox.KindDir})
	}
	base.Rules = append(append([]sandbox.Rule(nil), base.Rules...), rules...)
	env := map[string]string{
		"TMPDIR":              filepath.Join(scratch, "tmp"),
		"HOME":                filepath.Join(scratch, "home"),
		"ANSIBLE_LOCAL_TEMP":  filepath.Join(scratch, "tmp"),
		"ANSIBLE_HOME":        filepath.Join(scratch, "cache"),
		"PYTHONPYCACHEPREFIX": filepath.Join(scratch, "cache"),
	}
	for k, v := range base.Env {
		env[k] = v
	}
	base.Env = env
	return base, nil
}

// workerEnv builds the worker's environment from parent, with extra's entries
// replacing any inherited entry of the same key, appended in sorted key order.
func workerEnv(parent []string, extra map[string]string) []string {
	out := make([]string, 0, len(parent)+len(extra))
	for _, e := range parent {
		if k, _, ok := strings.Cut(e, "="); ok {
			if _, override := extra[k]; override {
				continue
			}
		}
		out = append(out, e)
	}
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		out = append(out, k+"="+extra[k])
	}
	return out
}

func (m *Manager) projectAllowed(project string) bool {
	if len(m.projects) == 0 {
		return true
	}
	return slices.Contains(m.projects, project)
}

// RunPlaybook spawns a fresh worker process for this run, executes the playbook
// over its unix socket, and terminates and cleans up the worker before returning.
func (m *Manager) RunPlaybook(ctx context.Context, project, scope, workingDir string, env map[string]string, externalFacts bool, onEvent func(protocol.StreamEvent), args ...string) (protocol.Result, error) {
	if !m.projectAllowed(project) {
		return protocol.Result{}, fmt.Errorf("no worker available for project %q", project)
	}

	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return protocol.Result{}, errors.New("worker manager is stopping")
	}
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()

	// Acquire a concurrency slot.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return protocol.Result{}, ctx.Err()
	case <-m.stopCh:
		return protocol.Result{}, errors.New("worker manager is stopping")
	}

	runID := int(m.nextID.Add(1))
	wlg := m.logger.With(zap.Int(logging.WorkerIDKey, runID))

	runDir := filepath.Join(m.dir, fmt.Sprintf("r-%d", runID))
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return protocol.Result{}, fmt.Errorf("create run dir %q: %w", runDir, err)
	}
	defer func() {
		//nolint:gosec // G703: runDir is under the operator-configured work directory
		_ = os.RemoveAll(runDir)
	}()

	var runtimeDir string
	if project != "" {
		runtimeDir = filepath.Join(m.base, project, fmt.Sprintf("run-%d", runID))
		if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
			return protocol.Result{}, fmt.Errorf("create runtime dir %q: %w", runtimeDir, err)
		}
		defer func() {
			//nolint:gosec // G703: runtimeDir is under the operator-configured work directory
			_ = os.RemoveAll(runtimeDir)
			//nolint:gosec // G703: remove the project directory if empty
			_ = os.Remove(filepath.Dir(runtimeDir))
		}()
	}

	socket := filepath.Join(runDir, "worker.sock")
	var manifestPath string
	if m.sandbox != nil {
		if _, ok := m.sandbox[project]; !ok {
			return protocol.Result{}, fmt.Errorf("no sandbox manifest for project %q", project)
		}
		scratch := filepath.Join(runDir, "s")
		socket = filepath.Join(scratch, "worker.sock")
		manifest, err := m.slotManifest(project, scratch, runtimeDir)
		if err != nil {
			return protocol.Result{}, err
		}
		manifestPath = filepath.Join(runDir, "sandbox.json")
		if err := manifest.WriteFile(manifestPath); err != nil {
			return protocol.Result{}, fmt.Errorf("write sandbox manifest: %w", err)
		}
	}

	cmdArgs := []string{"worker", "--socket", socket, "--worker-id", strconv.Itoa(runID),
		"-s", m.serverConfig, "-p", m.projectConfig}
	if manifestPath != "" {
		cmdArgs = append(cmdArgs, "--sandbox", manifestPath)
	}
	if runtimeDir != "" {
		cmdArgs = append(cmdArgs, "--runtime-dir", runtimeDir)
	}

	//nolint:gosec // G204: binPath and the arguments are built from operator configuration
	cmd := exec.Command(m.binPath, cmdArgs...)
	if m.envFor != nil {
		if extra := m.envFor(project); len(extra) > 0 {
			cmd.Env = workerEnv(os.Environ(), extra)
		}
	}
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return protocol.Result{}, fmt.Errorf("spawn worker %d: %w", runID, err)
	}
	pid := cmd.Process.Pid
	wlg.Debugw("worker started", "pid", pid, "socket", socket, "project", project)

	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		_ = cmd.Wait()
		return protocol.Result{}, errors.New("worker manager is stopping")
	}
	m.active[runID] = cmd
	m.mu.Unlock()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	defer func() {
		m.mu.Lock()
		delete(m.active, runID)
		m.mu.Unlock()

		// Stop the worker process group and wait for it to exit.
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		var waitErr error
		select {
		case waitErr = <-waitDone:
		case <-time.After(workerShutdownTimeout):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			waitErr = <-waitDone
		}
		wlg.Debugw("worker stopped", "pid", pid, "project", project, "err", waitErr)
	}()

	// Cancel dialing or running if the manager stops or the worker exits early.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-m.stopCh:
			cancelRun()
		case <-stopWatch:
		}
	}()

	dialCtx, cancelDial := context.WithCancel(runCtx)
	defer cancelDial()
	dialStop := make(chan struct{})
	var earlyExit atomic.Pointer[error]
	go func() {
		select {
		case err := <-waitDone:
			// Put the wait result back so the deferred cleanup doesn't block.
			waitDone <- err
			earlyExit.Store(&err)
			cancelDial()
		case <-dialStop:
		}
	}()

	cli, err := Dial(dialCtx, socket)
	close(dialStop)
	if err != nil {
		if ex := earlyExit.Load(); ex != nil {
			return protocol.Result{}, fmt.Errorf("worker %d exited before ready: %w", runID, *ex)
		}
		return protocol.Result{}, fmt.Errorf("dial worker %d: %w", runID, err)
	}
	defer func() { _ = cli.Close() }()

	return cli.RunPlaybook(runCtx, project, scope, workingDir, env, externalFacts, onEvent, args...)
}

// Stop signals all active worker processes to terminate, waits for in-flight
// runs to finish cleanup, and removes the manager's temporary directory.
// It is safe to call more than once.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return nil
	}
	m.stopping = true
	close(m.stopCh)
	procs := make([]*exec.Cmd, 0, len(m.active))
	for _, cmd := range m.active {
		procs = append(procs, cmd)
	}
	m.mu.Unlock()

	for _, cmd := range procs {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
	}
	m.wg.Wait()
	//nolint:gosec // G703: m.dir is the operator-configured work directory
	_ = os.RemoveAll(m.dir)
	return nil
}
