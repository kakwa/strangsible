package housekeeping_test

import (
	"context"
	"fmt"
	"testing"
	"time"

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

func seedRun(t GinkgoTInterface, st *store.DB, id uint64, project string, finished time.Time) {
	t.Helper()
	run := store.RunRecord{
		ID: id, Project: project, Playbook: "site",
		StartedAt: finished.Add(-time.Minute), FinishedAt: finished,
		State: store.RunStateCompleted, Success: true,
	}
	if err := st.SaveRun(context.Background(), store.RunInput{Run: run}); err != nil {
		Fail(fmt.Sprintf("SaveRun(%d) error: %v", id, err))
	}
}

var _ = Describe("Retention", func() {
	It("prunes runs according to the global and per-project policies", func() {
		st := testutil.OpenDB(GinkgoT(), "maintenance")
		defer st.Close()
		now := time.Now().UTC()

		seedRun(GinkgoT(), st, 1, "home", now.Add(-72*time.Hour))
		seedRun(GinkgoT(), st, 2, "home", now.Add(-time.Hour))
		seedRun(GinkgoT(), st, 3, "edge", now.Add(-2*time.Hour))
		seedRun(GinkgoT(), st, 4, "edge", now.Add(-time.Hour))

		projects := []cfg.ProjectConfig{
			{Name: "home"},
			{Name: "edge", Retention: cfg.RetentionConfig{MaxCount: 1}},
		}
		m := housekeeping.NewRetention(st, cfg.RetentionConfig{MaxAge: 24 * time.Hour, Interval: time.Minute},
			func() []cfg.ProjectConfig { return projects }, zap.NewNop())
		Expect(m).NotTo(BeNil())
		m.Once(context.Background())

		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(2), "remaining runs = %v, want home #2 and edge #4", runs)
		for _, r := range runs {
			Expect([]uint64{2, 4}).To(ContainElement(r.ID), "unexpected remaining run %d", r.ID)
		}
	})

	It("returns a nil task when no policy is configured", func() {
		st := testutil.OpenDB(GinkgoT(), "maintenance")
		defer st.Close()
		projects := []cfg.ProjectConfig{{Name: "home"}}
		Expect(housekeeping.NewRetention(st, cfg.RetentionConfig{}, func() []cfg.ProjectConfig { return projects }, zap.NewNop())).To(BeNil())
		// A nil task is safe for callers that do not check the constructor result.
		var m *housekeeping.Task
		m.Once(context.Background())
		m.Run(context.Background())
	})
})
