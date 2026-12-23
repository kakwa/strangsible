// Package jobmanager is the master side of playbook execution: it spawns, supervises and dispatches to worker child
// processes running the interpreter (jobworker); both halves talk over JSON-RPC.
package jobmanager

import (
	"context"

	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	ansible "github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/sandbox"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Supervision tuning. Package variables so tests can shorten the intervals.
var (
	healthInterval         = 10 * time.Second
	pingTimeout            = 10 * time.Second
	pingFailuresToKill     = 2 // consecutive failed pings before a live process is killed
	restartBackoffBase     = 500 * time.Millisecond
	restartBackoffMax      = 30 * time.Second
	maxConsecutiveFailures = 10
	failureReset           = 5 * time.Minute // a worker up this long is forgiven its failures
)

// restartDelay is the backoff before restart attempt number n (n is the
// number of consecutive failures). The first attempt is immediate.
func restartDelay(fails int) time.Duration {
	if fails <= 0 {
		return 0
	}
	d := restartBackoffBase
	for i := 1; i < fails; i++ {
		d *= 2
		if d >= restartBackoffMax {
			return restartBackoffMax
		}
	}
	return d
}

// slot is one fixed place in the worker pool: its socket path, the current
// process and connection, and its supervision state.
type slot struct {
	id         int
	socket     string
	project    string    // the project this worker serves; empty only in a shared pool
	runtimeDir string    // per-project directory for the worker's runtime files
	manifest   string    // sandbox manifest path, empty when sandboxing is off
	cmd        *exec.Cmd // current process, nil while (re)spawning or dead
	cli        *Client
	fails      int // consecutive failures since the last clean run
	restarts   int
	lastStart  time.Time // when the current process came up
	pingFails  int
	dead       bool // gave up after maxConsecutiveFailures consecutive failures
}

// ManagerOption customises a worker pool at construction time.
type ManagerOption func(*Manager)

// WithProjects pins every worker to one project: for each given project the manager spawns count workers serving only
// that project; without it (or with an empty list) one shared pool serves every project.
func WithProjects(names []string) ManagerOption {
	return func(m *Manager) { m.projects = names }
}

// WithSandbox applies a Landlock manifest (keyed by project name) to each worker process; workers for a project
// without a manifest are not sandboxed.
func WithSandbox(manifests map[string]sandboxing.Manifest) ManagerOption {
	return func(m *Manager) { m.sandbox = manifests }
}

// WithWorkdir places worker sockets, sandbox manifests and per-slot scratch directories under dir; without it, under a
// "workdir" subdirectory of the server configuration file's directory.
func WithWorkdir(dir string) ManagerOption {
	return func(m *Manager) { m.workdir = dir }
}

// WithWorkerEnv registers a function returning the extra environment handed to each project's workers at spawn time
// (keyed by project name; the empty name is the shared pool, which gets nothing). The master uses it to hand every
// worker a machine token scoped to its own project.
func WithWorkerEnv(envFor func(project string) map[string]string) ManagerOption {
	return func(m *Manager) { m.envFor = envFor }
}

// Manager owns the master's worker child processes: it spawns them, dials their unix sockets, dispatches runs across
// them and keeps them alive, restarting failing workers with a growing backoff until a slot gives up and Down() closes.
type Manager struct {
	binPath       string
	serverConfig  string
	projectConfig string
	ctx           context.Context // used to spawn workers (dialing)
	logger        *zap.SugaredLogger

	mu       sync.Mutex
	slots    []*slot
	jobs     map[int]int64 // in-flight runs per slot id
	rr       int
	stopping bool
	down     chan struct{}
	downOnce sync.Once
	stopCh   chan struct{}

	sandbox  map[string]sandboxing.Manifest         // nil when sandboxing is disabled
	projects []string                               // pinned projects; empty for a shared pool
	workdir  string                                 // base for sockets, manifests, scratch and runtime dirs
	envFor   func(project string) map[string]string // extra worker environment per project (WithWorkerEnv)

	base string         // resolved workdir base (m.workdir or its default)
	dir  string         // per-instance subdirectory holding sockets, manifests and scratch
	wg   sync.WaitGroup // watch and supervise goroutines
}

// NewManager spawns count worker child processes per project (binPath worker ...) and dials their unix sockets; the
// socket directory is created under the workdir and removed by Stop with each slot's runtime directory.
func NewManager(ctx context.Context, binPath, serverConfig, projectConfig string, count int, logger *zap.Logger, opts ...ManagerOption) (*Manager, error) {
	m := &Manager{
		binPath:       binPath,
		serverConfig:  serverConfig,
		projectConfig: projectConfig,
		ctx:           ctx,
		logger:        logging.WithComponent(logger, logging.ComponentWorkerManager),
		jobs:          map[int]int64{},
		down:          make(chan struct{}),
		stopCh:        make(chan struct{}),
	}
	for _, opt := range opts {
		opt(m)
	}

	base := m.workdir
	if base == "" {
		base = filepath.Join(filepath.Dir(serverConfig), "workdir")
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("create workdir %q: %w", base, err)
	}
	m.base = base
	// The instance directory holds worker sockets, sandbox manifests and scratch directories. Its name stays short:
	// unix socket paths cap at 108 bytes, and a sandboxed worker's socket sits two levels below this directory.
	dir, err := os.MkdirTemp(base, "w-")
	if err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	m.dir = dir

	// Every worker is pinned to one project: each gets its own runtime directory under the workdir and, when sandboxed,
	// its own manifest and scratch directory, so a playbook cannot see a sibling project's files or credentials.
	names := m.projects
	if names == nil && m.sandbox != nil {
		names = make([]string, 0, len(m.sandbox))
		for name := range m.sandbox {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		names = []string{""}
	} else {
		sort.Strings(names)
	}
	for _, name := range names {
		for i := 0; i < count; i++ {
			s, err := m.newSlot(name, i)
			if err != nil {
				_ = m.Stop()
				return nil, err
			}
			if err := m.addSlot(s); err != nil {
				_ = m.Stop()
				return nil, err
			}
		}
	}

	return m, nil
}

// newSlot builds the i'th slot of project name ("" is the shared pool): socket path, per-project runtime directory
// and, for sandboxed workers, scratch directory and sandbox manifest.
func (m *Manager) newSlot(name string, i int) (*slot, error) {
	s := &slot{
		id:      len(m.slots),
		project: name,
		socket:  filepath.Join(m.dir, fmt.Sprintf("worker-%d.sock", len(m.slots))),
	}
	if name != "" {
		// The runtime directory holds this worker's project files (embedded Ansible plugins, SSH bridge lock), under
		// the workdir outside the instance directory.
		runtimeDir := filepath.Join(m.base, name, fmt.Sprintf("worker-%d", i))
		if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
			return nil, fmt.Errorf("create runtime dir %q: %w", runtimeDir, err)
		}
		s.runtimeDir = runtimeDir
	}
	if m.sandbox == nil {
		return s, nil
	}
	if _, ok := m.sandbox[name]; !ok {
		return nil, fmt.Errorf("no sandbox manifest for project %q", name)
	}
	scratch := filepath.Join(m.dir, "scratch-"+safeName(name)+"-"+strconv.Itoa(i))
	s.socket = filepath.Join(scratch, "worker.sock")
	manifest, err := m.slotManifest(name, scratch, s.runtimeDir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(m.dir, fmt.Sprintf("sandbox-%s-%d.json", safeName(name), i))
	if err := manifest.WriteFile(path); err != nil {
		return nil, fmt.Errorf("write sandbox manifest: %w", err)
	}
	s.manifest = path
	return s, nil
}

// workerLog returns the manager's logger tagged with this slot's stable id.
// The current pid is added to entries that refer to a live process.
func (s *slot) workerLog(lg *zap.SugaredLogger) *zap.SugaredLogger {
	return lg.With(zap.Int(logging.WorkerIDKey, s.id))
}

// addSlot starts one worker and its supervision goroutine.
func (m *Manager) addSlot(s *slot) error {
	m.slots = append(m.slots, s)
	if err := m.start(s); err != nil {
		return fmt.Errorf("spawn worker %d: %w", s.id, err)
	}
	m.mu.Lock()
	pid := s.cmd.Process.Pid
	m.mu.Unlock()
	m.wg.Add(1)
	go m.watch(s)
	s.workerLog(m.logger).Infow("worker started",
		"pid", pid, "socket", s.socket, "project", s.project)
	return nil
}

// slotList returns the slot slice, fixed after NewManager; take m.mu to read
// or change any slot's mutable fields.
func (m *Manager) slotList() []*slot {
	return m.slots
}

// snapshot copies the slot's mutable fields; the caller must hold m.mu.
func (s *slot) snapshot() (cli *Client, cmd *exec.Cmd, restarts int) {
	return s.cli, s.cmd, s.restarts
}

// slotManifest clones the project's base policy, adding this worker's private scratch and runtime directories; the
// unix socket lives inside the scratch directory, so granting it exposes no other worker's scratch or socket.
func (m *Manager) slotManifest(name, scratch, runtimeDir string) (sandboxing.Manifest, error) {
	base := m.sandbox[name]
	for _, dir := range []string{scratch, filepath.Join(scratch, "tmp"), filepath.Join(scratch, "home"), filepath.Join(scratch, "cache")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return base, fmt.Errorf("create sandbox scratch dir %q: %w", dir, err)
		}
	}
	rules := []sandboxing.Rule{
		{Path: scratch, Mode: sandboxing.ModeRW, Kind: sandboxing.KindDir, Refer: true, ResolveUnix: true},
	}
	if runtimeDir != "" {
		rules = append(rules, sandboxing.Rule{Path: runtimeDir, Mode: sandboxing.ModeRW, Kind: sandboxing.KindDir})
	}
	base.Rules = append(base.Rules, rules...)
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

func safeName(name string) string {
	out := []rune(name)
	for i, r := range out {
		if r != '.' && r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			out[i] = '_'
		}
	}
	return string(out)
}

// workerEnv builds the worker's environment from parent, with extra's entries
// replacing any inherited entry of the same key. The extra keys are appended in
// sorted order so the child environment is deterministic.
func workerEnv(parent []string, extra map[string]string) []string {
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	skip := make(map[string]bool, len(keys))
	for _, k := range keys {
		skip[k] = true
	}
	out := make([]string, 0, len(parent)+len(keys))
	for _, e := range parent {
		if k, _, ok := strings.Cut(e, "="); ok && skip[k] {
			continue
		}
		out = append(out, e)
	}
	for _, k := range keys {
		out = append(out, k+"="+extra[k])
	}
	return out
}

// start spawns one worker process, dials its socket and publishes the pair on the slot; called by NewManager and the
// slot's watch goroutine.
func (m *Manager) start(s *slot) error {
	// A killed worker leaves its socket file behind; remove it before the
	// replacement listens on the same path.
	_ = os.Remove(s.socket)

	args := []string{"worker", "--socket", s.socket, "--worker-id", strconv.Itoa(s.id),
		"-s", m.serverConfig, "-p", m.projectConfig}
	if s.manifest != "" {
		args = append(args, "--sandbox", s.manifest)
	}
	if s.runtimeDir != "" {
		args = append(args, "--runtime-dir", s.runtimeDir)
	}
	//nolint:gosec // G204: binPath and the arguments are built from operator configuration
	cmd := exec.Command(m.binPath, args...)
	// The worker's environment is the master's, with the slot's extra entries
	// (e.g. the project's machine token) replacing any inherited value of the
	// same key.
	if m.envFor != nil {
		if env := m.envFor(s.project); len(env) > 0 {
			cmd.Env = workerEnv(os.Environ(), env)
		}
	}
	// Worker logs go to the master's stderr, tagged by process.
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // kill the whole group on stop
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start process: %w", err)
	}

	cli, err := Dial(m.ctx, s.socket)
	if err != nil {
		// Kill the whole group: the process is ours (Setpgid) and may
		// have started children of its own.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
		return fmt.Errorf("dial: %w", err)
	}

	m.mu.Lock()
	stopping := m.stopping
	if !stopping {
		s.cmd = cmd
		s.cli = cli
		s.lastStart = time.Now()
	}
	m.mu.Unlock()

	if stopping {
		_ = cli.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	}
	return nil
}

// watch reaps the worker process of one slot and restarts it on unexpected
// exit. It runs for the life of the slot.
func (m *Manager) watch(s *slot) {
	defer m.wg.Done()

	for {
		m.mu.Lock()
		cmd := s.cmd
		m.mu.Unlock()
		if cmd == nil {
			return // stopping or permanently dead
		}
		if err := cmd.Wait(); err != nil {
			s.workerLog(m.logger).Warnw("worker exited",
				"pid", cmd.Process.Pid, "error", err)
		}
		if !m.replace(s) {
			return
		}
	}
}

// replace retires the just-exited process and spawns a replacement, backing off with each consecutive failure; it
// returns false when the slot will not restart (stopping, or it gave up after maxConsecutiveFailures failures).
func (m *Manager) replace(s *slot) bool {
	m.mu.Lock()
	if s.cli != nil {
		_ = s.cli.Close()
		s.cli = nil
	}
	s.cmd = nil
	s.restarts++
	gaveUp := m.recordFailure(s)
	fails := s.fails
	m.mu.Unlock()
	if gaveUp || !m.sleepCtx(restartDelay(fails)) {
		return false
	}

	for {
		m.mu.Lock()
		stopping := m.stopping
		m.mu.Unlock()
		if stopping {
			return false
		}

		if err := m.start(s); err != nil {
			m.mu.Lock()
			gaveUp := m.recordFailure(s)
			stopping = m.stopping // Stop may have raced with start
			fails := s.fails
			m.mu.Unlock()
			if gaveUp || stopping {
				return false
			}
			s.workerLog(m.logger).Errorw("worker restart failed", "error", err)
			if !m.sleepCtx(restartDelay(fails)) {
				return false
			}
			continue
		}

		m.mu.Lock()
		if s.cmd == nil {
			// start bailed out while the manager was stopping.
			m.mu.Unlock()
			return false
		}
		pid := s.cmd.Process.Pid
		m.mu.Unlock()
		s.workerLog(m.logger).Infow("worker restarted", "pid", pid)
		return true
	}
}

// recordFailure counts one slot failure (unexpected exit or failed restart) and gives the slot up once
// maxConsecutiveFailures is exceeded, closing Down; callers must hold m.mu. Returns true when the slot must not restart.
func (m *Manager) recordFailure(s *slot) bool {
	if m.stopping {
		return false
	}
	s.fails++
	if s.fails <= maxConsecutiveFailures {
		return false
	}
	s.dead = true
	s.workerLog(m.logger).Errorw("worker permanently down after consecutive failures",
		"failures", s.fails)
	m.downOnce.Do(func() { close(m.down) })
	return true
}

// sleepCtx sleeps for d, returning false if the manager is stopping first.
func (m *Manager) sleepCtx(d time.Duration) bool {
	if d <= 0 {
		select {
		case <-m.stopCh:
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-m.stopCh:
		return false
	case <-t.C:
		return true
	}
}

// Start begins the supervisor: it periodically pings every worker and restarts one that stops answering, so a hung
// process (alive but not serving) is replaced like a dead one; returns when ctx is canceled or the manager stops.
func (m *Manager) Start(ctx context.Context) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.supervise(ctx)
	}()
}

func (m *Manager) supervise(ctx context.Context) {
	t := time.NewTicker(healthInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-t.C:
		}
		m.checkHealth()
	}
}

// checkHealth pings every live worker; one that does not answer pingFailuresToKill times in a row is killed and
// restarted by its watch goroutine. A ping forgives the slot's failures after failureReset of uptime.
func (m *Manager) checkHealth() {
	for _, s := range m.slotList() {
		m.mu.Lock()
		cli, cmd, _ := s.snapshot()
		m.mu.Unlock()
		if cli == nil || cmd == nil {
			continue // dead, stopping, or (re)spawning
		}

		pctx, cancel := context.WithTimeout(m.ctx, pingTimeout)
		err := cli.Ping(pctx)
		cancel()
		if err != nil {
			m.mu.Lock()
			s.pingFails++
			kill := s.pingFails >= pingFailuresToKill
			if kill {
				s.pingFails = 0
			}
			m.mu.Unlock()
			if kill {
				s.workerLog(m.logger).Errorw("worker unresponsive, killing it for restart",
					"pid", cmd.Process.Pid, "error", err)
				// SIGKILL: a hung worker may not answer a graceful stop.
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			} else {
				s.workerLog(m.logger).Warnw("worker did not answer ping",
					"pid", cmd.Process.Pid, "error", err)
			}
			continue
		}

		m.mu.Lock()
		s.pingFails = 0
		if s.fails > 0 && time.Since(s.lastStart) > failureReset {
			s.fails = 0
		}
		m.mu.Unlock()
	}
}

// pickSlot returns the next live round-robin slot that can serve the project, counting its new in-flight run; nil
// when none is left. Pinned workers serve only their project; shared-pool slots (no project) serve everything.
func (m *Manager) pickSlot(project string) (*slot, *Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping || len(m.slots) == 0 {
		return nil, nil
	}
	n := len(m.slots)
	for i := 0; i < n; i++ {
		c := m.slots[(m.rr+i)%n]
		if c.dead || c.cli == nil {
			continue
		}
		if c.project != "" && c.project != project {
			continue
		}
		m.rr = (m.rr + i + 1) % n
		m.jobs[c.id]++
		return c, c.cli
	}
	return nil, nil
}

func (m *Manager) RunPlaybook(ctx context.Context, project, scope, workingDir string, externalFacts bool, args ...string) (ansible.Result, error) {
	s, cli := m.pickSlot(project)
	if cli == nil {
		if m.projects != nil {
			return ansible.Result{}, fmt.Errorf("no worker available for project %q", project)
		}
		return ansible.Result{}, fmt.Errorf("no workers available")
	}
	defer func() {
		m.mu.Lock()
		m.jobs[s.id]--
		m.mu.Unlock()
	}()

	return cli.RunPlaybook(ctx, project, scope, workingDir, externalFacts, args...)
}

// Down returns a channel closed when a worker slot is permanently down (it
// exhausted maxConsecutiveFailures consecutive restart attempts).
func (m *Manager) Down() <-chan struct{} {
	return m.down
}

// Stop terminates every worker child process, closes the client connections
// and removes the socket directory. It is safe to call more than once.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return nil
	}
	m.stopping = true
	close(m.stopCh)
	var clients []*Client
	var procs []*exec.Cmd
	for _, s := range m.slots {
		if s.cli != nil {
			clients = append(clients, s.cli)
			s.cli = nil
		}
		if s.cmd != nil {
			procs = append(procs, s.cmd)
			s.cmd = nil
		}
	}
	m.mu.Unlock()

	for _, cli := range clients {
		_ = cli.Close()
	}
	for _, cmd := range procs {
		// Kill the whole process group: the worker spawns no children of
		// its own today, but this keeps it so if it ever does.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	m.wg.Wait()
	//nolint:gosec // G703: m.dir is the operator-configured work directory
	_ = os.RemoveAll(m.dir)
	// Remove the per-project runtime directories of this instance's slots;
	// a project directory left empty is removed as well.
	for _, s := range m.slots {
		if s.runtimeDir == "" {
			continue
		}
		//nolint:gosec // G703: runtimeDir was built from operator configuration
		_ = os.RemoveAll(s.runtimeDir)
		//nolint:gosec // G703: the parent project directory is likewise operator-controlled
		_ = os.Remove(filepath.Dir(s.runtimeDir))
	}
	return nil
}
