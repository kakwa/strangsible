package ansible_playbook_wrapper_test

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/tests/testutil"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func namedTarget(name string, dir string) cfg.ProjectConfig {
	writeInventory(dir)
	return cfg.ProjectConfig{
		Name: name,
		Playbooks: []cfg.PlaybookConfig{{
			Name:        "site",
			ProjectName: name,
			Playbook:    "site.yml",
			Inventory:   "inventory",
			WorkingDir:  dir,
		}},
	}
}

var _ = Describe("Ansible", func() {
	It("triggers targets and records a run for each", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, namedTarget("zeta", GinkgoT().TempDir()), namedTarget("alpha", GinkgoT().TempDir()))
		executed := make(chan string, 4)
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{namedTarget("zeta", GinkgoT().TempDir()), namedTarget("alpha", GinkgoT().TempDir())},
			executorFunc(func(_ context.Context, project, _ string, _ string, _ bool, _ ...string) (ansible_playbook_wrapper.Result, error) {
				executed <- project
				return ansible_playbook_wrapper.Result{
					Hosts: []ansible_playbook_wrapper.HostSummary{{
						Host: "web1", TaskCounters: store.TaskCounters{Ok: 1},
					}},
				}, nil
			}),
			st, zap.NewNop(),
		)

		Expect(apr.Trigger(ctx, "alpha", "site")).ToNot(HaveOccurred())
		Expect(apr.Trigger(ctx, "zeta", "site")).ToNot(HaveOccurred())
		got := []string{<-executed, <-executed}
		Expect(got).To(Equal([]string{"alpha", "zeta"}))
		runs, err := st.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		projects := []string{runs[0].Project, runs[1].Project}
		Expect(projects).To(ContainElement("alpha"))
		Expect(projects).To(ContainElement("zeta"))
	})

	It("marks the run in-flight while the executor runs and surfaces the runner error", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, namedTarget("prod", GinkgoT().TempDir()))
		id := uuid.New()
		Expect(st.SaveRun(ctx, store.RunInput{Run: store.RunRecord{
			ID: id, Project: "prod", Playbook: "site", State: store.RunStateQueued,
		}})).ToNot(HaveOccurred())

		var stateDuringRun string
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(ctx context.Context, _, _, _ string, _ bool, _ ...string) (ansible_playbook_wrapper.Result, error) {
				record, err := st.Run(ctx, id)
				Expect(err).ToNot(HaveOccurred())
				stateDuringRun = record.State
				return ansible_playbook_wrapper.Result{ExitCode: 3},
					errors.New("worker socket closed")
			}),
			st, zap.NewNop(),
		)
		err := apr.Trigger(ansible_playbook_wrapper.WithRunID(ctx, id), "prod", "site")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("worker socket closed"))
		Expect(stateDuringRun).To(Equal(store.RunStateRunning))

		run, err := st.Run(ctx, id)
		Expect(err).ToNot(HaveOccurred())
		runs, _ := st.ListRuns(ctx, 10)
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].ID).To(Equal(id))
		Expect(run.State).To(Equal(store.RunStateCompleted))
		Expect(run.Success).To(BeFalse())
		Expect(run.ExitCode).To(Equal(3))
	})

	It("records a cancelled run when the run context is cancelled", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, namedTarget("prod", GinkgoT().TempDir()))
		id := uuid.New()
		Expect(st.SaveRun(ctx, store.RunInput{Run: store.RunRecord{
			ID: id, Project: "prod", Playbook: "site", State: store.RunStateQueued,
		}})).ToNot(HaveOccurred())

		runCtx, cancel := context.WithCancel(ansible_playbook_wrapper.WithRunID(ctx, id))
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				cancel()
				return ansible_playbook_wrapper.Result{}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(runCtx, "prod", "site")).ToNot(HaveOccurred())
		run, err := st.Run(ctx, id)
		Expect(err).ToNot(HaveOccurred())
		Expect(run.Canceled).To(BeTrue())
		Expect(run.State).To(Equal(store.RunStateCancelled))
		Expect(run.Success).To(BeFalse())
	})

	It("creates host rows only for the hosts reported in the recap", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier")
		syncTargets(GinkgoT(), st, namedTarget("prod", GinkgoT().TempDir()))
		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return ansible_playbook_wrapper.Result{
					Hosts: []ansible_playbook_wrapper.HostSummary{
						{Host: "web1", TaskCounters: store.TaskCounters{Ok: 1}},
						{Host: "db1", TaskCounters: store.TaskCounters{Ok: 1, Changed: 1}},
					},
				}, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(ctx, "prod", "site")).ToNot(HaveOccurred())

		// Only reported hosts exist; web2 never ran, so it has no row.
		hosts, err := st.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(2))
		byName := map[string]store.HostRecord{}
		for _, h := range hosts {
			byName[h.Name] = h
		}
		Expect(byName["web1"].LastStatus).To(Equal("ok"))
		Expect(byName["db1"].LastStatus).To(Equal("changed"))
		Expect(byName).NotTo(HaveKey("web2"))
	})
})
