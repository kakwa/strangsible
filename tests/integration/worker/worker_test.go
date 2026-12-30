package worker_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ansible"
	"github.com/kakwa/strangsible/controller/worker/protocol"
	"github.com/kakwa/strangsible/controller/worker/server"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestJobworkerIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Jobworker Integration Suite")
}

// The worker owns one embedded Ansible interpreter per process, so the suite
// shares a single runner for every spec. The runner's workdir is where the
// Ansible plugins are installed; the playbooks live in a separate directory
// the runner chdirs into per run.
var (
	runner    *ansible.Runner
	runnerDir string
	pbdir     string
	scratch   string
)

var _ = BeforeSuite(func() {
	var err error
	runnerDir, err = os.MkdirTemp("", "strangsible-jobworker-runner-*")
	Expect(err).ToNot(HaveOccurred())
	pbdir, err = os.MkdirTemp("", "strangsible-jobworker-playbooks-*")
	Expect(err).ToNot(HaveOccurred())
	scratch, err = os.MkdirTemp("", "strangsible-jobworker-scratch-*")
	Expect(err).ToNot(HaveOccurred())
	runner, err = ansible.NewRunner(nil, runnerDir)
	Expect(err).ToNot(HaveOccurred())
})

var _ = AfterSuite(func() {
	if runner != nil {
		runner.Close()
	}
	_ = os.RemoveAll(runnerDir)
	_ = os.RemoveAll(pbdir)
	_ = os.RemoveAll(scratch)
})

// writePlaybook writes one playbook into the shared playbook directory and
// returns its path.
func writePlaybook(t GinkgoTInterface, name, data string) string {
	t.Helper()
	path := filepath.Join(pbdir, name)
	Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
	return path
}

// skipIfAnsibleMissing skips the spec when the embedded Python environment has
// no ansible package: the run then fails inside the interpreter, and the
// failure surfaces in the reply's error like any other run failure.
func skipIfAnsibleMissing(t GinkgoTInterface, reply protocol.RunReply) {
	t.Helper()
	if strings.Contains(reply.Error, "No module named 'ansible'") {
		t.Skip("ansible is not installed in the embedded Python environment")
	}
}

// newStore opens a private database with the "home" project synced, so the
// worker can resolve the project row by name.
func newStore(t GinkgoTInterface) *store.DB {
	t.Helper()
	st := testutil.OpenDB(t, "jobworker")
	t.Cleanup(func() { _ = st.Close() })
	Expect(st.SyncProjects(context.Background(), []cfg.ProjectConfig{
		{Name: "home", Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
		}},
	})).To(Succeed())
	return st
}

// newServer builds a worker over the shared runner, attaching facts when non-nil.
func newServer(facts server.ExternalFactsProvider) *server.Server {
	s := server.NewServer(runner, nil, scratch, zap.NewNop())
	if facts != nil {
		s = s.WithExternalFacts(facts)
	}
	return s
}

// localArgs are the playbook args of a run against the implicit localhost
// with the local connection, like the embedded-interpreter wrapper tests.
func localArgs(pb string) []string {
	return []string{"-i", "localhost,", "-e", "ansible_connection=local", pb}
}

// echoPlaybook returns a playbook that writes the given template to
// outName in its own directory with diff output enabled, so the test can
// inspect both what the playbook saw (the file) and what the worker reports
// back (the task diff).
func echoPlaybook(name, template, outName string) string {
	return writePlaybook(GinkgoT(), name, `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Echo variable
      ansible.builtin.copy:
        content: "`+template+`"
        dest: "{{ playbook_dir }}/`+outName+`"
      diff: true
`)
}

var _ = Describe("Jobworker", func() {
	var st *store.DB
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
		st = newStore(GinkgoT())
	})

	It("runs a playbook and returns the structured result", func() {
		pb := writePlaybook(GinkgoT(), "hello.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		srv := newServer(nil)
		var (
			started  []string
			streamed []protocol.TaskOutcome
		)
		reply := srv.RunPlaybook(protocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb),
		}, func(ev protocol.StreamEvent) {
			switch ev.Type {
			case protocol.EventTaskStart:
				started = append(started, ev.TaskStart.Task)
			case protocol.EventTask:
				streamed = append(streamed, *ev.Task)
			}
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		Expect(reply.Hosts).To(HaveLen(1))
		Expect(reply.Hosts[0].Host).To(Equal("localhost"))
		Expect(reply.Hosts[0].Ok).To(Equal(1))
		Expect(reply.Tasks).To(HaveLen(1))
		Expect(reply.Tasks[0].Task).To(Equal("Say hello"))
		Expect(reply.Tasks[0].Status).To(Equal("ok"))
		Expect(started).To(Equal([]string{"Say hello"}))
		Expect(streamed).To(HaveLen(1))
		Expect(streamed[0].Task).To(Equal("Say hello"))
		Expect(streamed[0].Status).To(Equal("ok"))
		Expect(streamed[0].FinishedAt).ToNot(BeZero())
	})

	It("reports a failed playbook with a non-zero exit code and structured error", func() {
		pb := writePlaybook(GinkgoT(), "fail.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Fail on purpose
      ansible.builtin.fail:
        msg: expected failure
`)
		srv := newServer(nil)
		reply := srv.RunPlaybook(protocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb),
		}, nil)
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.ExitCode).ToNot(BeZero())
		Expect(reply.Hosts).To(HaveLen(1))
		Expect(reply.Hosts[0].Failed).To(Equal(1))
		Expect(reply.Tasks).To(HaveLen(1))
		Expect(reply.Tasks[0].Status).To(Equal("failed"))
		Expect(reply.Tasks[0].Error).To(ContainSubstring("expected failure"))
		Expect(reply.DisplayTail).To(ContainSubstring("expected failure"))
	})

	It("fails a run with requested external facts on a worker without a facts store", func() {
		pb := writePlaybook(GinkgoT(), "hello_nofacts.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		srv := newServer(nil)
		reply := srv.RunPlaybook(protocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), ExternalFacts: true,
		}, nil)
		Expect(reply.Error).To(ContainSubstring("no store"))
	})

	It("injects the stored facts of the project's hosts", func() {
		now := time.Now().UTC()
		err := st.SaveRun(ctx, store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "site",
				StartedAt: now.Add(-time.Minute), FinishedAt: now,
				ExitCode: 0, Success: true, Hosts: 1,
			},
			Hosts: []store.HostRunRecord{{
				Project: "home", Host: "web1", Playbook: "site",
				StartedAt: now.Add(-time.Minute), DurationMS: 1234,
				ExitCode: 0, Success: true,
				TaskCounters: store.TaskCounters{Ok: 2},
			}},
			Facts: map[string]json.RawMessage{
				"web1": json.RawMessage(`{"ansible_os_family": "RedHat"}`),
			},
		})
		Expect(err).ToNot(HaveOccurred())

		pb := echoPlaybook("echo_fact.yml", "os={{ external_fact.web1.ansible_os_family }}", "echo_fact_out.txt")
		srv := newServer(st)
		reply := srv.RunPlaybook(protocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), ExternalFacts: true,
		}, nil)
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		out, err := os.ReadFile(filepath.Join(pbdir, "echo_fact_out.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(ContainSubstring("os=RedHat"))
	})
})
