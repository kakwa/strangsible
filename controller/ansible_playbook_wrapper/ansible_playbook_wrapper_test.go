package ansible_playbook_wrapper

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	cpy "go.nhat.io/cpy/v3"
)

// TestMain initializes the interpreter on the main goroutine, parks the GIL
// (PyEval_SaveThread) while the tests run, and finalizes afterwards.
func TestMain(m *testing.M) {
	runtime.LockOSThread()
	cpy.Py_InitializeEx(false)
	if rc := cpy.PyRun_SimpleString(setupScript); rc != 0 {
		_, _ = os.Stderr.WriteString(pythonError("python setup").Error() + "\n")
		cpy.Py_Finalize()
		os.Exit(1)
	}
	// Release the GIL held by the initializing thread so the tests can take it.
	tstate := cpy.PyEval_SaveThread()
	code := m.Run()
	cpy.PyEval_RestoreThread(tstate)
	cpy.Py_Finalize()
	os.Exit(code)
}

func TestAnsiblePlaybookWrapper(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AnsiblePlaybookWrapper Suite")
}

// acquirePython pins the calling goroutine to one OS thread and acquires the
// GIL on it, returning a release function. Ginkgo runs every node body in a
// fresh goroutine, and CPython keeps the thread state created by
// PyGILState_Ensure in thread-local storage keyed to the OS thread: the GIL
// must be released from the very goroutine (hence OS thread) that acquired
// it, and every other cgo call in the spec must stay on that thread too.
// The returned release function must therefore be deferred in the spec body
// itself — t.Cleanup cannot be used, because Ginkgo runs cleanup nodes in a
// separate goroutine from the spec body that registered them.
func acquirePython() (release func()) {
	runtime.LockOSThread()
	state := cpy.PyGILState_Ensure()
	return func() {
		cpy.PyGILState_Release(state)
		runtime.UnlockOSThread()
	}
}

func runPython(t GinkgoTInterface, script string) {
	t.Helper()
	if rc := cpy.PyRun_SimpleString(script); rc != 0 {
		t.Fatal(pythonError("python script"))
	}
}

var _ = Describe("isSSHConnectionFailure", func() {
	for _, tt := range []struct {
		name   string
		result Result
		want   bool
	}{
		{
			name:   "successful run",
			result: Result{ExitCode: 0, Errors: []store.PlaybookLog{{Message: "ssh handshake failed"}}},
			want:   false,
		},
		{
			name: "pending host key",
			result: Result{
				ExitCode: 2,
				Errors: []store.PlaybookLog{{
					Event:   "error",
					Message: "fatal: [host]: UNREACHABLE! ssh: handshake failed: host key SHA256:abc is pending approval",
				}},
			},
			want: true,
		},
		{
			name: "unreachable task",
			result: Result{
				ExitCode: 2,
				Tasks: []TaskResult{{
					Task:   "Gather Facts",
					Host:   "host",
					Status: "unreachable",
					Error:  "ssh dial tcp 127.0.0.1:22: connect: connection refused",
				}},
			},
			want: true,
		},
		{
			name: "ordinary task failure",
			result: Result{
				ExitCode: 2,
				Tasks: []TaskResult{{
					Task:   "Install package",
					Host:   "host",
					Status: "failed",
					Error:  "package not found",
				}},
			},
			want: false,
		},
	} {
		It(tt.name, func() {
			Expect(isSSHConnectionFailure(tt.result)).To(Equal(tt.want))
		})
	}
})

var _ = Describe("runFailure", func() {
	It("returns nil for a successful run", func() {
		Expect(runFailure(Result{ExitCode: 0}, nil)).ToNot(HaveOccurred())
	})

	It("includes the display tail in a playbook failure", func() {
		err := runFailure(Result{
			ExitCode:    4,
			DisplayTail: "ERROR! the playbook could not be found",
		}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exited with code 4"))
		Expect(err.Error()).To(ContainSubstring("ERROR! the playbook could not be found"))
	})

	It("wraps an SSH connection failure and keeps the display tail", func() {
		err := runFailure(Result{
			ExitCode:    4,
			DisplayTail: "fatal: [host]: UNREACHABLE! ssh: handshake failed",
			Tasks: []TaskResult{{
				Task:   "Gather Facts",
				Host:   "host",
				Status: "unreachable",
				Error:  "ssh: handshake failed",
			}},
		}, nil)
		Expect(errors.Is(err, ErrSSHConnection)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("ssh: handshake failed"))
	})

	It("returns a transport error unchanged", func() {
		runErr := errors.New("worker connection lost")
		Expect(runFailure(Result{}, runErr)).To(Equal(runErr))
	})

	It("appends the display tail to a transport or setup error", func() {
		err := runFailure(Result{
			DisplayTail: "Traceback (most recent call last):\nRuntimeError: boom",
		}, errors.New("ansible: playbook run failed"))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ansible: playbook run failed"))
		Expect(err.Error()).To(ContainSubstring("RuntimeError: boom"))
	})
})

var _ = Describe("inventoryFailure", func() {
	It("flags a missing inventory path and includes the captured output", func() {
		pb := cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: GinkgoT().TempDir()}
		err := inventoryFailure(pb, Result{DisplayTail: "WARNING: no inventory"}, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(filepath.Join(pb.WorkingDir, "hosts.yml")))
		Expect(err.Error()).To(ContainSubstring("does not exist"))
		Expect(err.Error()).To(ContainSubstring("WARNING: no inventory"))
	})

	It("accepts an existing inventory file or directory", func() {
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("localhost\n"), 0o600)).To(Succeed())
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())

		Expect(os.Mkdir(filepath.Join(dir, "inventory"), 0o755)).To(Succeed())
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "inventory", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
	})

	It("accepts an inline host list and an omitted inventory", func() {
		dir := GinkgoT().TempDir()
		Expect(inventoryFailure(cfg.PlaybookConfig{Inventory: "sun.kakwalab.ovh,", WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
		Expect(inventoryFailure(cfg.PlaybookConfig{WorkingDir: dir}, Result{}, nil)).ToNot(HaveOccurred())
	})

	It("keeps an existing failure and adds the missing inventory", func() {
		pb := cfg.PlaybookConfig{Inventory: "hosts.yml", WorkingDir: GinkgoT().TempDir()}
		base := errors.New("worker socket closed")
		err := inventoryFailure(pb, Result{}, base)
		Expect(errors.Is(err, base)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("does not exist"))
		Expect(err.Error()).To(ContainSubstring("worker socket closed"))
	})
})

var _ = Describe("aggregateTaskHosts", func() {
	It("folds task results per host into status, diff and occurrence count", func() {
		got := aggregateTaskHosts([]TaskResult{
			{Host: "dns", Status: "skipped"},
			{Host: "dns", Status: "skipped"},
			{Host: "web", Status: "failed", Error: "boom"},
			{Host: "dns", Status: "changed", Diff: "+x"},
			{Host: "web", Status: "ok"},
		})
		want := []taskHostResult{
			{Host: "dns", Status: "changed", Diff: "+x", Items: 3},
			{Host: "web", Status: "failed", Error: "boom", Items: 2},
		}
		Expect(got).To(Equal(want))
	})
})

var _ = Describe("readResults", func() {
	It("maps python results, summary and errors to go types", func() {
		release := acquirePython()
		defer release()
		runPython(GinkgoT(), `
import sys
m = sys.modules['strangsible_results_store']
m.results = [
    {'task': 'Say hello', 'host': 'web1', 'status': 'ok', 'diff': '', 'error': ''},
    {'task': 'Write marker', 'host': 'web1', 'status': 'changed',
     'diff': '--- before\n+++ after\n+new', 'error': ''},
    {'task': 'Fail on purpose', 'host': 'web2', 'status': 'failed',
     'diff': '', 'error': 'boom'},
]
m.summary = [
    {'host': 'web1', 'ok': 1, 'changed': 1, 'unreachable': 0,
     'failed': 0, 'skipped': 0, 'rescued': 0, 'ignored': 0},
    {'host': 'web2', 'ok': 0, 'changed': 0, 'unreachable': 0,
     'failed': 1, 'skipped': 0, 'rescued': 0, 'ignored': 0},
]
m.errors = [
    {'event': 'error', 'message': 'Task failed: boom'},
]
`)

		hosts, tasks, errs := readResults()
		wantHosts := []HostSummary{
			{Host: "web1", TaskCounters: store.TaskCounters{Ok: 1, Changed: 1}},
			{Host: "web2", TaskCounters: store.TaskCounters{Failed: 1}},
		}
		Expect(hosts).To(Equal(wantHosts))
		wantTasks := []TaskResult{
			{Task: "Say hello", Host: "web1", Status: "ok"},
			{Task: "Write marker", Host: "web1", Status: "changed", Diff: "--- before\n+++ after\n+new"},
			{Task: "Fail on purpose", Host: "web2", Status: "failed", Error: "boom"},
		}
		Expect(tasks).To(Equal(wantTasks))
		wantErrs := []store.PlaybookLog{{Event: "error", Message: "Task failed: boom"}}
		Expect(errs).To(Equal(wantErrs))
		Expect(hostStatus(hosts[0])).To(Equal("changed"))
		Expect(hostStatus(hosts[1])).To(Equal("failed"))
	})

	It("returns nothing for an empty python store", func() {
		release := acquirePython()
		defer release()
		runPython(GinkgoT(), `
import sys
m = sys.modules['strangsible_results_store']
m.results = []
m.summary = []
m.errors = []
`)
		hosts, tasks, errs := readResults()
		Expect(hosts).To(BeEmpty())
		Expect(tasks).To(BeEmpty())
		Expect(errs).To(BeEmpty())
	})
})

var _ = Describe("readFacts", func() {
	It("maps python facts to json, converting custom objects via __str__", func() {
		release := acquirePython()
		defer release()
		runPython(GinkgoT(), `
import sys
class Custom:
    def __str__(self):
        return 'custom-value'
m = sys.modules['strangsible_facts_store']
m.facts = {
    'web1': {
        'hostname': 'web1',
        'uptime': 42,
        'ratio': 1.5,
        'ready': True,
        'missing': None,
        'interfaces': ['eth0', 'lo'],
        'nested': {'address': '10.0.0.1'},
        'weird': Custom(),
    },
}
`)

		facts := readFacts()
		Expect(facts).To(HaveKey("web1"))
		var got map[string]any
		Expect(json.Unmarshal(facts["web1"], &got)).To(Succeed())
		want := map[string]any{
			"hostname":   "web1",
			"uptime":     float64(42),
			"ratio":      1.5,
			"ready":      true,
			"missing":    nil,
			"interfaces": []any{"eth0", "lo"},
			"nested":     map[string]any{"address": "10.0.0.1"},
			"weird":      "custom-value",
		}
		Expect(got).To(Equal(want))
	})

	It("returns nothing when the python store has no facts attribute", func() {
		release := acquirePython()
		defer release()
		runPython(GinkgoT(), `
import sys
sys.modules['strangsible_facts_store'].facts = None
`)
		Expect(readFacts()).To(BeEmpty())
	})
})
