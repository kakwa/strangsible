package pool

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/kakwa/strangsible/controller/worker/protocol"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kakwa/strangsible/controller/worker/sandbox"
	"github.com/kakwa/strangsible/controller/worker/server"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
)

// TestMain lets the test binary double as the fake worker process: the
// manager spawns "binPath worker --socket ...", so the tests pass the test
// binary itself as binPath and intercept the "worker" argument here.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		os.Exit(runFakeWorker(os.Args[2:]))
	}
	// A coverage build (e.g. `make coverage`) instruments this binary, so a
	// re-exec'd fake worker that exits without going through the test harness
	// would make the runtime print "warning: GOCOVERDIR not set, no coverage
	// data emitted" for every worker. Point the workers at a throwaway
	// GOCOVERDIR instead; their coverage data is discarded.
	if testing.CoverMode() != "" {
		if dir, err := os.MkdirTemp("", "jobmanager-gocover"); err == nil {
			os.Setenv("GOCOVERDIR", dir)
		}
	}
	os.Exit(m.Run())
}

// TestJobManager is the Ginkgo bootstrap. The existing TestMain above still
// runs first (it spawns the fake worker processes); the suite runs inside it.
func TestJobManager(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JobManager Suite")
}

// runFakeWorker serves the worker JSON-RPC API on the given socket. It runs
// until SIGTERM, or for FAKE_WORKER_LIFETIME when set (crash-loop tests).
// With FAKE_WORKER_HUNG no service is registered, so Ping fails while the
// socket stays open (a hung worker).
func runFakeWorker(args []string) int {
	var socket string
	var workerID int
	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			continue
		}
		switch args[i] {
		case "--socket":
			socket = args[i+1]
		case "--worker-id":
			workerID, _ = strconv.Atoi(args[i+1])
		}
	}
	if socket == "" {
		return 1
	}
	defer os.Remove(socket)
	// Record what the manager told this process about itself, so the parent
	// can check that slot ids and pids line up across the process boundary.
	info := fmt.Sprintf("%d %d\n", workerID, os.Getpid())
	if err := os.WriteFile(socket+".info", []byte(info), 0o600); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 1
	}
	// Record the machine token the manager handed this process, so the parent
	// can check the injection crossed the process boundary.
	if f := os.Getenv("FAKE_WORKER_TOKEN_FILE"); f != "" {
		if err := os.WriteFile(f, []byte(os.Getenv("STRANGSIBLE_TOKEN")), 0o600); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			return 1
		}
	}

	var srv http.Handler = http.NotFoundHandler()
	if os.Getenv("FAKE_WORKER_HUNG") == "" {
		srv = server.NewRPCServer(fakeHandler{})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
		var lifetime <-chan time.Time
		if v := os.Getenv("FAKE_WORKER_LIFETIME"); v != "" {
			d, err := time.ParseDuration(v)
			if err == nil {
				lifetime = time.After(d)
			}
		}
		select {
		case <-sig:
		case <-lifetime:
		}
		cancel()
		close(done)
	}()

	if err := server.Serve(ctx, socket, srv, zap.NewNop(), 0); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 1
	}
	<-done
	return 0
}

// fakeHandler answers RunPlaybook with a canned result and streams its task.
type fakeHandler struct{}

func (fakeHandler) RunPlaybook(_ protocol.RunArgs, onEvent func(protocol.StreamEvent)) protocol.RunReply {
	task := protocol.TaskOutcome{Task: "Say hello", Host: "web1", Status: "ok"}
	if onEvent != nil {
		onEvent(protocol.StreamEvent{Type: protocol.EventTaskStart, TaskStart: &protocol.TaskStart{Task: task.Task}})
		onEvent(protocol.StreamEvent{Type: protocol.EventTask, Task: &task})
	}
	return protocol.RunReply{
		Result: protocol.Result{
			Hosts: []protocol.HostCounters{{Host: "web1", TaskCounters: store.TaskCounters{Ok: 1}}},
			Tasks: []protocol.TaskOutcome{task},
		},
	}
}

// newFakeManager starts a manager whose workers are fake (this test binary).
// env sets environment variables for the worker child processes.
func newFakeManager(t GinkgoTInterface, n int, env map[string]string) *Manager {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	m, err := NewManager(context.Background(), os.Args[0], "/dev/null", "/dev/null", n, zap.NewNop(),
		WithWorkdir(t.TempDir()))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

// withFastSupervision shortens the supervision intervals for the duration of
// the test.
func withFastSupervision(t GinkgoTInterface) {
	t.Helper()
	oldHealth := healthInterval
	oldBase := restartBackoffBase
	oldMax := maxConsecutiveFailures
	oldReset := failureReset
	healthInterval = 100 * time.Millisecond
	restartBackoffBase = 10 * time.Millisecond
	maxConsecutiveFailures = 3
	failureReset = time.Minute
	t.Cleanup(func() {
		healthInterval = oldHealth
		restartBackoffBase = oldBase
		maxConsecutiveFailures = oldMax
		failureReset = oldReset
	})
}

// waitFor polls f until it is true or the timeout elapses.
func waitFor(t GinkgoTInterface, what string, f func() bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// pidOf returns the PID of the manager's single worker.
func pidOf(t GinkgoTInterface, m *Manager) int {
	t.Helper()
	for _, st := range m.WorkerStatuses(context.Background()) {
		return st.PID
	}
	t.Fatal("no worker slot found")
	return 0
}

var _ = Describe("slot", func() {
	It("tags log entries with the slot's worker id", func() {
		core, logs := observer.New(zap.DebugLevel)
		(&slot{id: 4}).workerLog(zap.New(core).Sugar()).Infow("entry")

		entries := logs.All()
		Expect(entries).To(HaveLen(1))
		Expect(entries[0].ContextMap()[logging.WorkerIDKey]).To(Equal(int64(4)))
	})
})

var _ = Describe("restartDelay", func() {
	cases := []struct {
		fails int
		want  time.Duration
	}{
		{0, 0},
		{1, 100 * time.Millisecond},
		{2, 200 * time.Millisecond},
		{3, 400 * time.Millisecond},
		{4, 800 * time.Millisecond},
		{5, 1 * time.Second}, // capped
		{10, 1 * time.Second},
	}
	for _, tc := range cases {
		It(fmt.Sprintf("restartDelay(%d) = %v", tc.fails, tc.want), func() {
			oldBase, oldMax := restartBackoffBase, restartBackoffMax
			restartBackoffBase, restartBackoffMax = 100*time.Millisecond, 1*time.Second
			defer func() { restartBackoffBase, restartBackoffMax = oldBase, oldMax }()
			Expect(restartDelay(tc.fails)).To(Equal(tc.want))
		})
	}
})

var _ = Describe("workerEnv", func() {
	It("replaces inherited keys and appends the extras sorted", func() {
		parent := []string{"PATH=/bin", "STRANGSIBLE_TOKEN=old", "HOME=/root"}
		env := workerEnv(parent, map[string]string{"STRANGSIBLE_TOKEN": "new", "B": "2", "A": "1"})
		Expect(env).To(Equal([]string{"PATH=/bin", "HOME=/root", "A=1", "B=2", "STRANGSIBLE_TOKEN=new"}))
	})

	It("returns the parent unchanged when there are no extras", func() {
		parent := []string{"PATH=/bin"}
		Expect(workerEnv(parent, nil)).To(Equal(parent))
	})
})

var _ = Describe("NewManager", func() {
	It("spawns live workers and wires up slots, sockets and ids", func() {
		m := newFakeManager(GinkgoT(), 2, nil)
		ctx := context.Background()

		sts := m.WorkerStatuses(ctx)
		Expect(sts).To(HaveLen(2))
		for _, st := range sts {
			Expect(st.PID).ToNot(BeZero())
			Expect(st.Alive).To(BeTrue())
			Expect(st.Socket).ToNot(BeEmpty())
			data, err := os.ReadFile(st.Socket + ".info")
			Expect(err).ToNot(HaveOccurred())
			var id, pid int
			_, err = fmt.Sscanf(string(data), "%d %d", &id, &pid)
			Expect(err).ToNot(HaveOccurred())
			Expect(id).To(Equal(st.ID))
			Expect(pid).To(Equal(st.PID))
		}

		_, err := os.Stat(m.dir)
		Expect(err).ToNot(HaveOccurred())
	})

	It("returns an error when the worker binary cannot be spawned", func() {
		_, err := NewManager(context.Background(), "/nonexistent/strangsible", "/dev/null", "/dev/null", 1, zap.NewNop(),
			WithWorkdir(GinkgoT().TempDir()))
		Expect(err).To(HaveOccurred())
	})

	It("hands each project's workers the environment from WithWorkerEnv", func() {
		dir := GinkgoT().TempDir()
		envFor := func(project string) map[string]string {
			if project == "" {
				return nil // the shared pool gets nothing
			}
			return map[string]string{
				"STRANGSIBLE_TOKEN":      "stw-" + project,
				"FAKE_WORKER_TOKEN_FILE": filepath.Join(dir, "token-"+project),
			}
		}
		m, err := NewManager(context.Background(), os.Args[0], "/dev/null", "/dev/null", 1, zap.NewNop(),
			WithWorkdir(dir), WithProjects([]string{"home", "edge"}), WithWorkerEnv(envFor))
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = m.Stop() }()
		for _, project := range []string{"home", "edge"} {
			data, err := os.ReadFile(filepath.Join(dir, "token-"+project))
			Expect(err).ToNot(HaveOccurred(), "project %s", project)
			Expect(string(data)).To(Equal("stw-"+project), "project %s", project)
		}
	})

	It("routes sandboxed runs by project", func() {
		manifests := map[string]sandbox.Manifest{
			"home": {Project: "home"},
			"edge": {Project: "edge"},
		}
		m, err := NewManager(context.Background(), os.Args[0], "/dev/null", "/dev/null", 1, zap.NewNop(),
			WithWorkdir(GinkgoT().TempDir()),
			WithSandbox(manifests))
		Expect(err).ToNot(HaveOccurred())
		GinkgoT().Cleanup(func() { _ = m.Stop() })
		ctx := context.Background()

		statuses := m.WorkerStatuses(ctx)
		Expect(statuses).To(HaveLen(2))
		seen := map[string]bool{}
		for _, st := range statuses {
			seen[st.Project] = true
			Expect(st.Socket).ToNot(BeEmpty())
		}
		Expect(seen["home"]).To(BeTrue())
		Expect(seen["edge"]).To(BeTrue())

		for _, project := range []string{"home", "edge"} {
			_, err := m.RunPlaybook(ctx, project, "", ".", nil, false, nil, "-m", "debug")
			Expect(err).ToNot(HaveOccurred())
		}
		_, err = m.RunPlaybook(ctx, "unknown", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Manager.RunPlaybook", func() {
	It("fans runs out to workers and reports results", func() {
		m := newFakeManager(GinkgoT(), 2, nil)
		ctx := context.Background()

		for i := 0; i < 4; i++ {
			var (
				started  []string
				streamed []protocol.TaskOutcome
			)
			result, err := m.RunPlaybook(ctx, "", "", ".", nil, false, func(ev protocol.StreamEvent) {
				switch ev.Type {
				case protocol.EventTaskStart:
					started = append(started, ev.TaskStart.Task)
				case protocol.EventTask:
					streamed = append(streamed, *ev.Task)
				}
			}, "-m", "debug")
			Expect(err).ToNot(HaveOccurred())
			Expect(result.ExitCode).To(Equal(0))
			Expect(result.Hosts).To(HaveLen(1))
			Expect(result.Hosts[0].Host).To(Equal("web1"))
			Expect(result.Hosts[0].Ok).To(Equal(1))
			Expect(result.Tasks).To(HaveLen(1))
			Expect(result.Tasks[0].Status).To(Equal("ok"))
			Expect(started).To(Equal([]string{"Say hello"}))
			Expect(streamed).To(HaveLen(1))
			Expect(streamed[0].Task).To(Equal("Say hello"))
		}
	})

	It("fails with a clear error once the manager has stopped", func() {
		m := newFakeManager(GinkgoT(), 1, nil)
		_ = m.Stop()

		_, err := m.RunPlaybook(context.Background(), "", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(Equal("no workers available"))
	})
})

var _ = Describe("supervision", func() {
	It("restarts a worker that dies", func() {
		withFastSupervision(GinkgoT())
		m := newFakeManager(GinkgoT(), 1, nil)
		ctx := context.Background()

		orig := pidOf(GinkgoT(), m)
		_ = syscall.Kill(orig, syscall.SIGKILL)

		waitFor(GinkgoT(), "worker to be restarted", func() bool {
			pid := pidOf(GinkgoT(), m)
			return pid != 0 && pid != orig
		}, 15*time.Second)

		st := m.WorkerStatuses(ctx)[0]
		Expect(st.Restarts).To(Equal(1))
		Expect(st.Alive).To(BeTrue())
	})

	It("kills a worker that stops answering pings", func() {
		withFastSupervision(GinkgoT())
		m := newFakeManager(GinkgoT(), 1, map[string]string{"FAKE_WORKER_HUNG": "1"})
		ctx := context.Background()

		orig := pidOf(GinkgoT(), m)
		st := m.WorkerStatuses(ctx)[0]
		Expect(st.PID).ToNot(BeZero())
		Expect(st.Alive).To(BeFalse())

		// One failed ping is tolerated; the second kills the process.
		m.checkHealth()
		m.checkHealth()

		waitFor(GinkgoT(), "hung worker to be restarted", func() bool {
			pid := pidOf(GinkgoT(), m)
			return pid != 0 && pid != orig
		}, 15*time.Second)

		// The replacement is also hung, so it is not alive either.
		Expect(m.WorkerStatuses(ctx)[0].Alive).To(BeFalse())
	})

	It("restarts a hung worker on its own via the supervisor loop", func() {
		withFastSupervision(GinkgoT())
		m := newFakeManager(GinkgoT(), 1, map[string]string{"FAKE_WORKER_HUNG": "1"})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		m.Start(ctx)

		orig := pidOf(GinkgoT(), m)

		// The supervisor pings every 100ms and kills after two failures.
		waitFor(GinkgoT(), "supervisor to restart the hung worker", func() bool {
			pid := pidOf(GinkgoT(), m)
			return pid != 0 && pid != orig
		}, 15*time.Second)
	})

	It("gives up after repeated crash-loops and closes Down", func() {
		withFastSupervision(GinkgoT())
		// The workers die 100ms after coming up, so the slot exhausts its
		// maxConsecutiveFailures (3) restarts quickly.
		m := newFakeManager(GinkgoT(), 1, map[string]string{"FAKE_WORKER_LIFETIME": "100ms"})

		select {
		case <-m.Down():
		case <-time.After(30 * time.Second):
			Fail("Down() was not closed after the worker crash-looped")
		}

		sts := m.WorkerStatuses(context.Background())
		Expect(sts).To(HaveLen(1))
		Expect(sts[0].PID).To(BeZero())
		Expect(sts[0].Restarts).To(BeNumerically(">=", 1))
	})
})

var _ = Describe("Manager.Stop", func() {
	It("is idempotent and removes the socket directory", func() {
		m := newFakeManager(GinkgoT(), 1, nil)

		Expect(m.Stop()).To(Succeed())
		Expect(m.Stop()).To(Succeed())
		_, err := os.Stat(m.dir)
		Expect(errors.Is(err, os.ErrNotExist)).To(BeTrue())
	})
})

// WorkerStatus describes one worker slot for test reporting. A slot is the
// fixed place in the pool of a worker process: the process (and its PID) may
// be replaced by a restart, but the slot keeps its id and restart counter.
type WorkerStatus struct {
	ID       int    `json:"id"`
	PID      int    `json:"pid"`
	Socket   string `json:"socket"`
	Project  string `json:"project,omitempty"`
	Alive    bool   `json:"alive"`
	Restarts int    `json:"restarts"`
}

// WorkerStatuses returns one entry per worker slot, with liveness probed
// over the worker's JSON-RPC API.
func (m *Manager) WorkerStatuses(ctx context.Context) []WorkerStatus {
	out := make([]WorkerStatus, 0, len(m.slots))
	for _, s := range m.slots {
		m.mu.Lock()
		cli, cmd, restarts := s.cli, s.cmd, s.restarts
		m.mu.Unlock()
		pid := 0
		if cmd != nil {
			pid = cmd.Process.Pid
		}

		alive := cli != nil && cli.Ping(ctx) == nil
		out = append(out, WorkerStatus{
			ID:       s.id,
			PID:      pid,
			Socket:   s.socket,
			Project:  s.project,
			Alive:    alive,
			Restarts: restarts,
		})
	}
	return out
}
