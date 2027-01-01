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
	"strings"
	"syscall"
	"testing"

	"github.com/kakwa/strangsible/controller/worker/protocol"

	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/kakwa/strangsible/controller/worker/sandbox"
	"github.com/kakwa/strangsible/controller/worker/server"
	store "github.com/kakwa/strangsible/model"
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

// runFakeWorker serves the worker JSON-RPC API on the given socket until SIGTERM.
func runFakeWorker(args []string) int {
	if os.Getenv("FAKE_WORKER_CRASH") != "" {
		return 2
	}
	var socket string
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && args[i] == "--socket" {
			socket = args[i+1]
		}
	}
	if socket == "" {
		return 1
	}
	defer os.Remove(socket)

	if f := os.Getenv("FAKE_WORKER_PID_FILE"); f != "" {
		file, err := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			return 1
		}
		_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
		_ = file.Close()
	}
	if f := os.Getenv("FAKE_WORKER_TOKEN_FILE"); f != "" {
		if err := os.WriteFile(f, []byte(os.Getenv("STRANGSIBLE_TOKEN")), 0o600); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			return 1
		}
	}

	var srv http.Handler = server.NewRPCServer(fakeHandler{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
		<-sig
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

// newFakeManager creates a manager whose workers are fake (this test binary).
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
	It("creates the workdir without pre-spawning workers", func() {
		m := newFakeManager(GinkgoT(), 2, nil)
		_, err := os.Stat(m.dir)
		Expect(err).ToNot(HaveOccurred())
		entries, err := os.ReadDir(m.dir)
		Expect(err).ToNot(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})

	It("fails when a pinned project has no sandbox manifest", func() {
		_, err := NewManager(context.Background(), os.Args[0], "/dev/null", "/dev/null", 1, zap.NewNop(),
			WithWorkdir(GinkgoT().TempDir()),
			WithProjects([]string{"home", "edge"}),
			WithSandbox(map[string]sandbox.Manifest{"home": {Project: "home"}}))
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Manager.RunPlaybook", func() {
	It("spawns a fresh worker per run, streams results, and cleans up", func() {
		pidFile := filepath.Join(GinkgoT().TempDir(), "pids")
		m := newFakeManager(GinkgoT(), 2, map[string]string{"FAKE_WORKER_PID_FILE": pidFile})
		ctx := context.Background()

		for i := 0; i < 3; i++ {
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

		// Each run used a distinct PID, and all run dirs were cleaned up.
		raw, err := os.ReadFile(pidFile)
		Expect(err).ToNot(HaveOccurred())
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		Expect(lines).To(HaveLen(3))
		seen := map[int]bool{}
		for _, line := range lines {
			pid, err := strconv.Atoi(line)
			Expect(err).ToNot(HaveOccurred())
			seen[pid] = true
		}
		Expect(seen).To(HaveLen(3))

		entries, err := os.ReadDir(m.dir)
		Expect(err).ToNot(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})

	It("hands each project's worker the environment from WithWorkerEnv", func() {
		dir := GinkgoT().TempDir()
		envFor := func(project string) map[string]string {
			if project == "" {
				return nil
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

		ctx := context.Background()
		for _, project := range []string{"home", "edge"} {
			_, err := m.RunPlaybook(ctx, project, "", ".", nil, false, nil, "-m", "debug")
			Expect(err).ToNot(HaveOccurred(), "project %s", project)
			data, err := os.ReadFile(filepath.Join(dir, "token-"+project))
			Expect(err).ToNot(HaveOccurred(), "project %s", project)
			Expect(string(data)).To(Equal("stw-"+project), "project %s", project)
		}
	})

	It("routes sandboxed runs by project and rejects unknown projects", func() {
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

		for _, project := range []string{"home", "edge"} {
			_, err := m.RunPlaybook(ctx, project, "", ".", nil, false, nil, "-m", "debug")
			Expect(err).ToNot(HaveOccurred())
		}
		_, err = m.RunPlaybook(ctx, "unknown", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
	})

	It("returns an error when the worker binary cannot be spawned", func() {
		m, err := NewManager(context.Background(), "/nonexistent/strangsible", "/dev/null", "/dev/null", 1, zap.NewNop(),
			WithWorkdir(GinkgoT().TempDir()))
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = m.Stop() }()

		_, err = m.RunPlaybook(context.Background(), "", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
	})

	It("returns promptly when a worker exits before becoming ready", func() {
		m := newFakeManager(GinkgoT(), 1, map[string]string{"FAKE_WORKER_CRASH": "1"})
		_, err := m.RunPlaybook(context.Background(), "", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exited before ready"))
	})

	It("fails with a clear error once the manager has stopped", func() {
		m := newFakeManager(GinkgoT(), 1, nil)
		_ = m.Stop()

		_, err := m.RunPlaybook(context.Background(), "", "", ".", nil, false, nil, "-m", "debug")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("stopping"))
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
