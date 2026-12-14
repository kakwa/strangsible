package jobworker_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/jobprotocol"
	"github.com/kakwa/strangsible/controller/jobworker"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/utils/redact"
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
	runner    *ansible_playbook_wrapper.Runner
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
	runner, err = ansible_playbook_wrapper.NewRunner(nil, runnerDir)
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
func skipIfAnsibleMissing(t GinkgoTInterface, reply jobprotocol.RunReply) {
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
	Expect(st.SyncProjects(context.Background(), []cfg.ProjectConfig{{Name: "home"}})).To(Succeed())
	return st
}

// newServer builds a worker over the shared runner. secrets and facts may be
// nil; when facts is non-nil it is attached through WithExternalFacts, so the
// setter itself is exercised by every facts spec.
func newServer(secrets jobworker.SecretProvider, facts jobworker.ExternalFactsProvider) *jobworker.Server {
	s := jobworker.NewServer(runner, nil, secrets, scratch, zap.NewNop())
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
		srv := newServer(nil, nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb),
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
		srv := newServer(nil, nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb),
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.ExitCode).ToNot(BeZero())
		Expect(reply.Hosts).To(HaveLen(1))
		Expect(reply.Hosts[0].Failed).To(Equal(1))
		Expect(reply.Tasks).To(HaveLen(1))
		Expect(reply.Tasks[0].Status).To(Equal("failed"))
		Expect(reply.Tasks[0].Error).To(ContainSubstring("expected failure"))
		Expect(reply.DisplayTail).To(ContainSubstring("expected failure"))
	})

	It("injects an internal secret, and masks it in the reported diff", func() {
		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "db", Value: "s3cr3t-value-xyz",
		})).To(Succeed())

		// The playbook writes the secret to a file: the file proves the raw
		// value reached the playbook, the reported diff proves it is masked.
		pb := echoPlaybook("echo_secret.yml", "password={{ strangsible_secrets.db }}", "echo_secret_out.txt")
		srv := newServer(jobworker.NewStoredSecretProvider(st, nil), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"db"},
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		Expect(reply.Tasks).To(HaveLen(1))
		Expect(reply.Tasks[0].Status).To(Equal("changed"))
		// The raw value reached the playbook...
		out, err := os.ReadFile(filepath.Join(pbdir, "echo_secret_out.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(ContainSubstring("s3cr3t-value-xyz"))
		// ...but the reported diff is masked.
		Expect(reply.Tasks[0].Diff).To(ContainSubstring(redact.Mask))
		Expect(reply.Tasks[0].Diff).ToNot(ContainSubstring("s3cr3t-value-xyz"))
	})

	It("exposes a JSON secret value as a structured variable", func() {
		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "cfg", Value: `{"port": 5432, "name": "main"}`,
		})).To(Succeed())

		pb := echoPlaybook("echo_json.yml", "port={{ strangsible_secrets.cfg.port }}", "echo_json_out.txt")
		srv := newServer(jobworker.NewStoredSecretProvider(st, nil), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"cfg"},
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		out, err := os.ReadFile(filepath.Join(pbdir, "echo_json_out.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(ContainSubstring("port=5432"))
	})

	It("keeps masking the old value of a rotated secret", func() {
		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "rot", Value: "old-value-abc",
		})).To(Succeed())
		// Rotate: the old value moves to the __old_values__ companion and
		// must keep being masked out of run output.
		_, err = st.UpdateSecret(ctx, pid, "rot", "new-value-def")
		Expect(err).ToNot(HaveOccurred())

		// The playbook echoes the old value literally, as stale output
		// would.
		pb := echoPlaybook("echo_old.yml", "stale=old-value-abc", "echo_old_out.txt")
		srv := newServer(jobworker.NewStoredSecretProvider(st, nil), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"rot"},
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.Tasks).To(HaveLen(1))
		Expect(reply.Tasks[0].Diff).To(ContainSubstring(redact.Mask))
		Expect(reply.Tasks[0].Diff).ToNot(ContainSubstring("old-value-abc"))
		Expect(reply.Tasks[0].Diff).ToNot(ContainSubstring("new-value-def"))
	})

	It("fails a run whose declared secret is not stored", func() {
		pb := writePlaybook(GinkgoT(), "hello_missing.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		srv := newServer(jobworker.NewStoredSecretProvider(st, nil), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"nope"},
		})
		Expect(reply.Error).To(ContainSubstring("not found"))
		Expect(reply.Error).To(ContainSubstring("nope"))
	})

	It("fails a run with declared secrets on a worker without a store", func() {
		pb := writePlaybook(GinkgoT(), "hello_nostore.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		srv := newServer(nil, nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"db"},
		})
		Expect(reply.Error).To(ContainSubstring("no store"))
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
		srv := newServer(nil, nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), ExternalFacts: true,
		})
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
		srv := newServer(nil, st)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), ExternalFacts: true,
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		out, err := os.ReadFile(filepath.Join(pbdir, "echo_fact_out.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(ContainSubstring("os=RedHat"))
	})

	It("resolves a vault-type secret from the live Vault KV store", func() {
		vc := testutil.VaultClient(GinkgoT())
		path := "projects/home/vaultdb"
		testutil.SeedKV(GinkgoT(), path, map[string]string{"db_vault": "vault-secret-value"})

		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "db_vault", Type: store.SecretTypeVault, Path: path,
		})).To(Succeed())

		pb := echoPlaybook("echo_vault.yml", "password={{ strangsible_secrets.db_vault }}", "echo_vault_out.txt")
		srv := newServer(jobworker.NewStoredSecretProvider(st, vc), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"db_vault"},
		})
		skipIfAnsibleMissing(GinkgoT(), reply)
		Expect(reply.Error).To(BeEmpty(), "run failed: %s", reply.Error)
		Expect(reply.ExitCode).To(Equal(0))
		out, err := os.ReadFile(filepath.Join(pbdir, "echo_vault_out.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(out)).To(ContainSubstring("vault-secret-value"))
		Expect(reply.Tasks[0].Diff).To(ContainSubstring(redact.Mask))
		Expect(reply.Tasks[0].Diff).ToNot(ContainSubstring("vault-secret-value"))
	})

	It("fails a run for a vault secret when the worker has no vault client", func() {
		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "db_novault", Type: store.SecretTypeVault, Path: "projects/home/novault",
		})).To(Succeed())

		pb := writePlaybook(GinkgoT(), "hello_novault.yml", `
- hosts: localhost
  gather_facts: false
  tasks:
    - name: Say hello
      ansible.builtin.debug:
        msg: hello
`)
		srv := newServer(jobworker.NewStoredSecretProvider(st, nil), nil)
		reply := srv.RunPlaybook(jobprotocol.RunArgs{
			Project: "home", WorkingDir: pbdir, Args: localArgs(pb), Secrets: []string{"db_novault"},
		})
		Expect(reply.Error).To(ContainSubstring("no vault client"))
	})
})
