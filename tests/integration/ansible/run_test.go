package ansible_test

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/controller/worker/protocol"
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
		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("zeta", GinkgoT().TempDir()), namedTarget("alpha", GinkgoT().TempDir())},
			executorFunc(func(_ context.Context, project, _ string, _ string, _ bool, _ ...string) (playbook.Result, error) {
				executed <- project
				return playbook.Result{
					Hosts: []playbook.HostSummary{{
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
		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(ctx context.Context, _, _, _ string, _ bool, _ ...string) (playbook.Result, error) {
				record, err := st.Run(ctx, id)
				Expect(err).ToNot(HaveOccurred())
				stateDuringRun = record.State
				return playbook.Result{ExitCode: 3},
					errors.New("worker socket closed")
			}),
			st, zap.NewNop(),
		)
		err := apr.Trigger(playbook.WithRunID(ctx, id), "prod", "site")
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

		runCtx, cancel := context.WithCancel(playbook.WithRunID(ctx, id))
		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (playbook.Result, error) {
				cancel()
				return playbook.Result{}, nil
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
		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (playbook.Result, error) {
				return playbook.Result{
					Hosts: []playbook.HostSummary{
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

	It("records each task in the store as it completes without duplicating on finalization", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier-stream-tasks")
		syncTargets(GinkgoT(), st, namedTarget("prod", GinkgoT().TempDir()))
		id := uuid.New()
		Expect(st.CreateRun(ctx, &store.RunRecord{
			ID: id, Project: "prod", Playbook: "site", State: store.RunStateQueued,
		})).To(Succeed())

		t1 := time.Date(2026, 6, 1, 10, 0, 1, 0, time.UTC)
		t2 := time.Date(2026, 6, 1, 10, 0, 5, 0, time.UTC)
		var (
			midRunTasks []store.TaskRunRecord
			midRunCur   string
			firstTaskID uint64
		)
		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			streamingExecutorFunc(func(ctx context.Context, _, _, _ string, _ bool, onEvent func(playbook.StreamEvent), _ ...string) (playbook.Result, error) {
				onEvent(playbook.StreamEvent{
					Type:      protocol.EventTaskStart,
					TaskStart: &playbook.TaskStart{Task: "Install nginx", StartedAt: t1},
				})
				midRun, err := st.Run(ctx, id)
				Expect(err).ToNot(HaveOccurred())
				midRunCur = midRun.CurrentTask

				task1 := playbook.TaskResult{
					Task: "Install nginx", Host: "web1", Status: "changed", Diff: "+nginx", FinishedAt: t1,
				}
				onEvent(playbook.StreamEvent{Type: protocol.EventTask, Task: &task1})
				midRunTasks, err = st.RunTasks(ctx, id)
				Expect(err).ToNot(HaveOccurred())
				Expect(midRunTasks).To(HaveLen(1))
				firstTaskID = midRunTasks[0].ID

				onEvent(playbook.StreamEvent{
					Type:      protocol.EventTaskStart,
					TaskStart: &playbook.TaskStart{Task: "Start nginx", StartedAt: t2},
				})
				task2 := playbook.TaskResult{
					Task: "Start nginx", Host: "web1", Status: "ok", FinishedAt: t2,
				}
				onEvent(playbook.StreamEvent{Type: protocol.EventTask, Task: &task2})
				return playbook.Result{
					Hosts: []playbook.HostSummary{{Host: "web1", TaskCounters: store.TaskCounters{Ok: 1, Changed: 1}}},
					Tasks: []playbook.TaskResult{task1, task2},
				}, nil
			}),
			st, zap.NewNop(),
		)

		Expect(apr.Trigger(playbook.WithRunID(ctx, id), "prod", "site")).ToNot(HaveOccurred())
		Expect(midRunCur).To(Equal("Install nginx"))
		Expect(midRunTasks).To(HaveLen(1))
		Expect(midRunTasks[0].Task).To(Equal("Install nginx"))

		finalRun, err := st.Run(ctx, id)
		Expect(err).ToNot(HaveOccurred())
		Expect(finalRun.CurrentTask).To(BeEmpty())

		finalTasks, err := st.RunTasks(ctx, id)
		Expect(err).ToNot(HaveOccurred())
		Expect(finalTasks).To(HaveLen(2))
		// Task 1 kept its original row ID and per-task FinishedAt timestamp.
		Expect(finalTasks[0].ID).To(Equal(firstTaskID))
		Expect(finalTasks[0].Task).To(Equal("Install nginx"))
		Expect(finalTasks[0].Diff).To(Equal("+nginx"))
		Expect(finalTasks[0].FinishedAt).To(BeTemporally("==", t1))
		Expect(finalTasks[1].Task).To(Equal("Start nginx"))
		Expect(finalTasks[1].FinishedAt).To(BeTemporally("==", t2))
	})

	It("preserves already-recorded tasks when the worker fails mid-run", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "applier-stream-crash")
		syncTargets(GinkgoT(), st, namedTarget("prod", GinkgoT().TempDir()))
		id := uuid.New()
		Expect(st.CreateRun(ctx, &store.RunRecord{
			ID: id, Project: "prod", Playbook: "site", State: store.RunStateQueued,
		})).To(Succeed())

		apr := playbook.New(
			[]cfg.ProjectConfig{namedTarget("prod", GinkgoT().TempDir())},
			streamingExecutorFunc(func(_ context.Context, _, _, _ string, _ bool, onEvent func(playbook.StreamEvent), _ ...string) (playbook.Result, error) {
				t := playbook.TaskResult{Task: "Completed before crash", Host: "web1", Status: "ok"}
				onEvent(playbook.StreamEvent{Type: protocol.EventTask, Task: &t})
				return playbook.Result{}, errors.New("worker died")
			}),
			st, zap.NewNop(),
		)
		err := apr.Trigger(playbook.WithRunID(ctx, id), "prod", "site")
		Expect(err).To(HaveOccurred())

		tasks, err := st.RunTasks(ctx, id)
		Expect(err).ToNot(HaveOccurred())
		Expect(tasks).To(HaveLen(1))
		Expect(tasks[0].Task).To(Equal("Completed before crash"))
	})
})
