package ansible_playbook_wrapper_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAnsiblePlaybookWrapperIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AnsiblePlaybookWrapper Integration Suite")
}

type executorFunc func(ctx context.Context, project, scope, workingDir string, externalFacts bool, args ...string) (ansible_playbook_wrapper.Result, error)

func (f executorFunc) RunPlaybook(ctx context.Context, project, scope, workingDir string, externalFacts bool, args ...string) (ansible_playbook_wrapper.Result, error) {
	return f(ctx, project, scope, workingDir, externalFacts, args...)
}

// writeInventory creates the inventory file test targets point at, so their
// runs are not rejected by the missing-inventory guard.
func writeInventory(dir string) {
	if err := os.WriteFile(filepath.Join(dir, "inventory"), []byte("localhost\n"), 0o600); err != nil {
		panic(err)
	}
}

func testTarget(dir string) cfg.ProjectConfig {
	writeInventory(dir)
	return cfg.ProjectConfig{
		Name:       "prod",
		WorkingDir: dir,
		Playbooks: []cfg.PlaybookConfig{{
			Name:        "site",
			ProjectName: "prod",
			Playbook:    "site.yml",
			Inventory:   "inventory",
			WorkingDir:  dir,
		}},
	}
}

// syncTargets persists the given project configs (and their playbooks) into
// the store, mirroring the server's startup sync: run recording resolves the
// project and playbook names against these rows, so every spec that records a
// run needs them first.
func syncTargets(t GinkgoTInterface, st *store.DB, projects ...cfg.ProjectConfig) {
	t.Helper()
	Expect(st.SyncProjects(context.Background(), projects)).To(Succeed())
}

var _ = Describe("Ansible", func() {
	It("passes check mode to the executor and marks the recorded run as a check", func() {
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		var gotArgs []string
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(_ context.Context, _, _, _ string, _ bool, args ...string) (ansible_playbook_wrapper.Result, error) {
				gotArgs = args
				return ansible_playbook_wrapper.Result{}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(ansible_playbook_wrapper.WithCheck(context.Background(), true), "prod", "site")).ToNot(HaveOccurred())
		Expect(gotArgs).To(ContainElement("--check"))

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Check).To(BeTrue())
	})

	It("passes the queued run's host limit to the executor and preserves it", func() {
		st := testutil.OpenDB(GinkgoT(), "applier-host-limit")
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		ctx := context.Background()
		record := store.RunRecord{
			Project: "prod", Playbook: "site", Limit: "web1",
		}
		Expect(st.CreateRun(ctx, &record)).ToNot(HaveOccurred())
		var gotArgs []string
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(_ context.Context, _, _, _ string, _ bool, args ...string) (ansible_playbook_wrapper.Result, error) {
				gotArgs = args
				return ansible_playbook_wrapper.Result{}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(ansible_playbook_wrapper.WithRunID(ctx, record.ID), "prod", "site")).ToNot(HaveOccurred())
		Expect(gotArgs).To(ContainElement("--limit"))
		Expect(gotArgs).To(ContainElement("web1"))

		run, err := st.Run(ctx, record.ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(run.Limit).To(Equal("web1"))
	})

	It("persists the run failure with the captured display tail", func() {
		st := testutil.OpenDB(GinkgoT(), "applier-run-error")
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return ansible_playbook_wrapper.Result{
					ExitCode:    4,
					DisplayTail: "ERROR! the playbook could not be found",
				}, nil
			}),
			st, zap.NewNop(),
		)
		err := apr.Trigger(context.Background(), "prod", "site")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("ERROR! the playbook could not be found"))

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Success).To(BeFalse())
		Expect(runs[0].ErrorMessage).To(ContainSubstring("exited with code 4"))
		Expect(runs[0].ErrorMessage).To(ContainSubstring("ERROR! the playbook could not be found"))
	})

	It("fails a run whose configured inventory file is missing", func() {
		dir := GinkgoT().TempDir()
		target := cfg.ProjectConfig{
			Name: "prod", WorkingDir: dir,
			Playbooks: []cfg.PlaybookConfig{{
				Name: "site", ProjectName: "prod", Playbook: "site.yml",
				Inventory: "hosts.yml", WorkingDir: dir,
			}},
		}
		st := testutil.OpenDB(GinkgoT(), "applier-missing-inventory")
		syncTargets(GinkgoT(), st, target)
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{target},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				// Ansible no-ops on a missing -i path and exits 0.
				return ansible_playbook_wrapper.Result{ExitCode: 0}, nil
			}),
			st, zap.NewNop(),
		)
		err := apr.Trigger(context.Background(), "prod", "site")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(filepath.Join(dir, "hosts.yml")))
		Expect(err.Error()).To(ContainSubstring("does not exist"))

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Success).To(BeFalse())
		Expect(runs[0].ErrorMessage).To(ContainSubstring("does not exist"))
	})

	It("accepts an inline inventory host list", func() {
		dir := GinkgoT().TempDir()
		target := cfg.ProjectConfig{
			Name: "netbsd", WorkingDir: dir,
			Playbooks: []cfg.PlaybookConfig{{
				Name: "sun-v100", ProjectName: "netbsd", Playbook: "netbsd.yml",
				Inventory: "sun.kakwalab.ovh,", WorkingDir: dir,
			}},
		}
		st := testutil.OpenDB(GinkgoT(), "applier-inline-inventory")
		syncTargets(GinkgoT(), st, target)
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{target},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return ansible_playbook_wrapper.Result{
					Hosts: []ansible_playbook_wrapper.HostSummary{{Host: "sun.kakwalab.ovh"}},
				}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(context.Background(), "netbsd", "sun-v100")).ToNot(HaveOccurred())

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Success).To(BeTrue())
	})

	It("keeps task results for every run", func() {
		result := ansible_playbook_wrapper.Result{
			Hosts: []ansible_playbook_wrapper.HostSummary{{
				Host:         "web1",
				TaskCounters: store.TaskCounters{Changed: 1},
			}},
			Tasks: []ansible_playbook_wrapper.TaskResult{{
				Task:   "Install nginx",
				Host:   "web1",
				Status: "changed",
				Diff:   "--- before\n+++ after\n@@ -1 +1 @@\n-old\n+new",
			}},
		}
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return result, nil
			}),
			st, zap.NewNop(),
		)
		for range 2 {
			Expect(apr.Trigger(context.Background(), "prod", "site")).ToNot(HaveOccurred())
		}

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		for _, run := range runs {
			tasks, err := st.RunTasks(context.Background(), run.ID)
			Expect(err).ToNot(HaveOccurred())
			Expect(tasks).To(HaveLen(1))
			Expect(tasks[0].Task).To(Equal("Install nginx"))
			Expect(tasks[0].Host).To(Equal("web1"))
			Expect(tasks[0].Status).To(Equal("changed"))
			Expect(tasks[0].Diff).To(ContainSubstring("+new"))
			Expect(tasks[0].RunID).To(Equal(run.ID))
		}
	})

	It("logs one task event per task with per-host details", func() {
		core, logs := observer.New(zap.InfoLevel)
		st := testutil.OpenDB(GinkgoT(), "applier-task-log")
		dir := GinkgoT().TempDir()
		syncTargets(GinkgoT(), st, testTarget(dir))
		result := ansible_playbook_wrapper.Result{
			Hosts: []ansible_playbook_wrapper.HostSummary{
				{Host: "web1", TaskCounters: store.TaskCounters{Ok: 1}},
				{Host: "web2", TaskCounters: store.TaskCounters{Failed: 1}},
			},
			Tasks: []ansible_playbook_wrapper.TaskResult{
				// Ansible records one result per loop item; these must collapse
				// into one host entry per task in the log.
				{Task: "Ensure nginx", Host: "web1", Status: "skipped"},
				{Task: "Ensure nginx", Host: "web1", Status: "ok"},
				{Task: "Ensure nginx", Host: "web2", Status: "skipped"},
				{Task: "Ensure nginx", Host: "web2", Status: "changed", Diff: "+ version"},
				{Task: "Write config", Host: "web2", Status: "failed", Error: "boom"},
			},
			Errors: []store.PlaybookLog{{Event: "error", Message: "Task failed: boom"}},
		}
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(dir)},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return result, nil
			}),
			st, zap.New(core),
		)
		runID := uuid.New()
		Expect(apr.Trigger(ansible_playbook_wrapper.WithRunID(context.Background(), runID), "prod", "site")).ToNot(HaveOccurred())

		wantInventory := filepath.Join(dir, "inventory")
		wantPlaybookFile := filepath.Join(dir, "site.yml")
		entries := logs.FilterMessage("playbook task applied").All()
		Expect(entries).To(HaveLen(2))
		type wantHost struct {
			host   string
			status string
			diff   string
			err    string
			items  int
		}
		wants := []struct {
			task    string
			hosts   []wantHost
			wantErr bool
		}{
			{
				task: "Ensure nginx",
				hosts: []wantHost{
					{host: "web1", status: "ok", items: 2},
					{host: "web2", status: "changed", diff: "+ version", items: 2},
				},
			},
			{
				task:    "Write config",
				hosts:   []wantHost{{host: "web2", status: "failed", err: "boom"}},
				wantErr: true,
			},
		}
		for i, want := range wants {
			entry := entries[i]
			fields := entry.ContextMap()
			Expect(fields["run"]).To(Equal(runID.String()))
			Expect(fields[logging.ComponentKey]).To(Equal(logging.ComponentAnsibleRunner))
			Expect(fields["playbook"]).To(Equal("site"))
			Expect(fields["playbook_file"]).To(Equal(wantPlaybookFile))
			Expect(fields["inventory"]).To(Equal(wantInventory))
			Expect(filepath.IsAbs(wantInventory)).To(BeTrue())
			Expect(filepath.IsAbs(wantPlaybookFile)).To(BeTrue())
			Expect(fields["task"]).To(Equal(want.task))
			Expect(fields).NotTo(HaveKey("host"))
			Expect(fields).NotTo(HaveKey("status"))

			rawHosts, ok := fields["hosts"].([]interface{})
			Expect(ok).To(BeTrue())
			Expect(rawHosts).To(HaveLen(len(want.hosts)))
			for j, raw := range rawHosts {
				host, ok := raw.(map[string]interface{})
				Expect(ok).To(BeTrue())
				expected := want.hosts[j]
				Expect(host["host"]).To(Equal(expected.host))
				Expect(host["status"]).To(Equal(expected.status))
				if expected.diff != "" {
					Expect(host["diff"]).To(Equal(expected.diff))
				}
				if expected.err != "" {
					Expect(host["error"]).To(Equal(expected.err))
				}
				if expected.items > 1 {
					Expect(host["items"]).To(Equal(expected.items))
				} else {
					Expect(host).NotTo(HaveKey("items"))
				}
			}

			if want.wantErr {
				Expect(entry.Level).To(Equal(zap.ErrorLevel))
				Expect(fields).To(HaveKey("error_logs"))
			} else {
				Expect(entry.Level).To(Equal(zap.InfoLevel))
			}
		}

		errEntries := logs.FilterMessage("playbook error log").All()
		Expect(errEntries).To(HaveLen(1))
		Expect(errEntries[0].ContextMap()["message"]).To(Equal("Task failed: boom"))
	})

	It("saves facts and does not erase them on a later fact-less run", func() {
		result := ansible_playbook_wrapper.Result{
			Facts: map[string]json.RawMessage{"web1": []byte(`{"ansible_hostname":"web1"}`)},
			Hosts: []ansible_playbook_wrapper.HostSummary{{
				Host:         "web1",
				TaskCounters: store.TaskCounters{Ok: 1},
			}},
		}
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		facts := result.Facts
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return result, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(context.Background(), "prod", "site")).ToNot(HaveOccurred())

		hostFact := func() json.RawMessage {
			hosts, err := st.ListHosts(context.Background())
			Expect(err).ToNot(HaveOccurred())
			Expect(hosts).To(HaveLen(1))
			return hosts[0].Facts
		}
		testutil.AssertJSONEqual(GinkgoT(), hostFact(), facts["web1"])

		// A later run without facts must not erase the last known blob.
		apr = ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return ansible_playbook_wrapper.Result{}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(context.Background(), "prod", "site")).ToNot(HaveOccurred())
		testutil.AssertJSONEqual(GinkgoT(), hostFact(), facts["web1"])
	})
})
