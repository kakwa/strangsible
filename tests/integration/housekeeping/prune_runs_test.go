package housekeeping_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/housekeeping"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestHousekeepingIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Housekeeping Integration Suite")
}

func seedRun(t GinkgoTInterface, st *store.DB, id uuid.UUID, project string, finished time.Time) {
	t.Helper()
	run := store.RunRecord{
		ID: id, Project: project, Playbook: "site",
		StartedAt: finished.Add(-time.Minute), FinishedAt: finished,
		State: store.RunStateCompleted, Success: true,
	}
	if err := st.SaveRun(context.Background(), store.RunInput{Run: run}); err != nil {
		Fail(fmt.Sprintf("SaveRun(%s) error: %v", id, err))
	}
}

var _ = Describe("PruneRunsJob", func() {
	It("prunes runs according to the global and per-project retention policies", func() {
		st := testutil.OpenDB(GinkgoT(), "housekeeping")
		defer st.Close()
		now := time.Now().UTC()

		// SaveRun resolves the project and playbook by name, so seed the rows
		// the runs below refer to.
		Expect(st.SyncProjects(context.Background(), []cfg.ProjectConfig{
			{Name: "home", Playbooks: []cfg.PlaybookConfig{{Name: "site", Inventory: "inventory.ini"}}},
			{Name: "edge", Playbooks: []cfg.PlaybookConfig{{Name: "site", Inventory: "inventory.ini"}}},
		})).To(Succeed())

		id1 := uuid.Must(uuid.NewV7())
		id2 := uuid.Must(uuid.NewV7())
		id3 := uuid.Must(uuid.NewV7())
		id4 := uuid.Must(uuid.NewV7())
		seedRun(GinkgoT(), st, id1, "home", now.Add(-72*time.Hour))
		seedRun(GinkgoT(), st, id2, "home", now.Add(-time.Hour))
		seedRun(GinkgoT(), st, id3, "edge", now.Add(-2*time.Hour))
		seedRun(GinkgoT(), st, id4, "edge", now.Add(-time.Hour))

		projects := []cfg.ProjectConfig{
			{Name: "home"},
			{Name: "edge", Retention: cfg.RetentionConfig{MaxCount: 1}},
		}
		j := housekeeping.NewPruneRunsJob(st, cfg.RetentionConfig{MaxAge: 24 * time.Hour, Interval: time.Minute},
			func() []cfg.ProjectConfig { return projects }, zap.NewNop())
		Expect(j).NotTo(BeNil())
		j.Once(context.Background())

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(2), "remaining runs = %v, want home #2 and edge #4", runs)
		for _, r := range runs {
			Expect([]uuid.UUID{id2, id4}).To(ContainElement(r.ID), "unexpected remaining run %s", r.ID)
		}
	})

	It("returns a nil job when no retention policy is configured", func() {
		st := testutil.OpenDB(GinkgoT(), "housekeeping")
		defer st.Close()
		projects := []cfg.ProjectConfig{{Name: "home"}}
		Expect(housekeeping.NewPruneRunsJob(st, cfg.RetentionConfig{}, func() []cfg.ProjectConfig { return projects }, zap.NewNop())).To(BeNil())
		// A nil job is safe for callers that do not check the constructor result.
		var j *housekeeping.Job
		j.Once(context.Background())
		j.Run(context.Background())
	})
})
