package store_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func seedRetentionRun(t GinkgoTInterface, st *store.DB, id uuid.UUID, project, state string, finished time.Time) {
	t.Helper()
	run := testRun(project, "site", finished)
	run.ID = id
	run.State = state
	Expect(st.SaveRun(context.Background(), store.RunInput{
		Run:   run,
		Hosts: []store.HostRunRecord{{Host: "h1", Ok: 1}},
		Tasks: []store.TaskStateRecord{{Host: "h1", Task: "install", Status: "ok", LastRunID: id}},
	})).To(Succeed())
}

var _ = Describe("Run retention", func() {
	It("prunes completed runs older than the max age without touching in-flight or other projects", func() {
		st := openStore(GinkgoT())
		defer st.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), st)
		now := time.Now().UTC()

		id1 := uuid.MustParse("01940000-0000-7000-8000-000000000001")
		id2 := uuid.MustParse("01940000-0000-7000-8000-000000000002")
		id3 := uuid.MustParse("01940000-0000-7000-8000-000000000003")
		id4 := uuid.MustParse("01940000-0000-7000-8000-000000000004")

		seedRetentionRun(GinkgoT(), st, id1, "home", store.RunStateCompleted, now.Add(-48*time.Hour))
		seedRetentionRun(GinkgoT(), st, id2, "home", store.RunStateCompleted, now.Add(-time.Hour))
		seedRetentionRun(GinkgoT(), st, id3, "home", store.RunStateRunning, now.Add(-72*time.Hour))
		seedRetentionRun(GinkgoT(), st, id4, "edge", store.RunStateCompleted, now.Add(-72*time.Hour))

		res, err := st.PruneRuns(ctx, "home", store.RetentionPolicy{MaxAge: 24 * time.Hour})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Runs).To(BeNumerically("==", 1))
		Expect(res.HostRuns).To(BeNumerically("==", 1))
		Expect(res.TaskResults).To(BeNumerically("==", 1))

		runs, err := st.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(3))
		for _, r := range runs {
			Expect(r.ID).ToNot(Equal(id1), "old completed run was not purged")
		}
		// In-flight and other projects' runs are never touched.
		_, err = st.Run(ctx, id3)
		Expect(err).ToNot(HaveOccurred(), "running run was purged")
		_, err = st.Run(ctx, id4)
		Expect(err).ToNot(HaveOccurred(), "other project's run was purged")

		taskRuns, err := st.RunTasks(ctx, id1)
		if err != nil {
			Expect(errors.Is(err, store.ErrNotFound)).To(BeTrue())
		}
		Expect(taskRuns).To(BeEmpty())
		changes, err := st.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		for _, change := range changes {
			Expect(change.LastRunID).ToNot(Equal(id1), "latest task state still points at the purged run")
		}
	})

	It("prunes down to the max count keeping the newest runs", func() {
		st := openStore(GinkgoT())
		defer st.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), st)
		now := time.Now().UTC()

		ids := make([]uuid.UUID, 4)
		for i := range ids {
			ids[i] = uuid.MustParse(fmt.Sprintf("01940000-0000-7000-8000-%012d", i+1))
			seedRetentionRun(GinkgoT(), st, ids[i], "home", store.RunStateCompleted, now.Add(time.Duration(i+1)*time.Hour))
		}
		res, err := st.PruneRuns(ctx, "home", store.RetentionPolicy{MaxCount: 2})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Runs).To(BeNumerically("==", 2))
		runs, err := st.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		Expect(runs[0].ID).To(Equal(ids[3]))
		Expect(runs[1].ID).To(Equal(ids[2]))

		// A disabled policy is a no-op.
		before := len(runs)
		res, err = st.PruneRuns(ctx, "home", store.RetentionPolicy{})
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Runs).To(BeZero())
		runs, _ = st.ListRuns(ctx, 10)
		Expect(runs).To(HaveLen(before))
	})
})
