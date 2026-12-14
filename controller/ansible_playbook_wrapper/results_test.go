package ansible_playbook_wrapper

import (
	"encoding/json"
	"os"
	"runtime"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	cpy "go.nhat.io/cpy/v3"

	"github.com/kakwa/strangsible/model"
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
