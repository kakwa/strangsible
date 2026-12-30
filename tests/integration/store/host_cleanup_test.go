package store_test

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func seedHostRun(t GinkgoTInterface, st *store.DB, id uuid.UUID, project string, finished time.Time, hosts []string) {
	t.Helper()
	run := testRun(project, "site", finished)
	run.ID = id
	run.State = store.RunStateCompleted

	recaps := make([]store.HostRunRecord, 0, len(hosts))
	tasks := make([]store.TaskStateRecord, 0, len(hosts))
	for _, name := range hosts {
		recaps = append(recaps, store.HostRunRecord{Host: name, Ok: 1})
		tasks = append(tasks, store.TaskStateRecord{Host: name, Task: "install", Status: "ok", LastRunID: id})
	}
	Expect(st.SaveRun(context.Background(), store.RunInput{
		Run: run, Hosts: recaps, Tasks: tasks,
	})).To(Succeed())
}

var _ = Describe("Host pruning", func() {
	It("removes stale hosts in the project and keeps fresh and other-project hosts", func() {
		st := openStore(GinkgoT())
		defer st.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), st)
		now := time.Now().UTC()

		// home/old was last seen 72h ago (stale past the 24h delay), home/recent
		// 1h ago (fresh), and edge/old 72h ago but in another project.
		seedHostRun(GinkgoT(), st, uuid.MustParse("01940000-0000-7000-8000-000000000001"), "home", now.Add(-72*time.Hour), []string{"old", "recent"})
		seedHostRun(GinkgoT(), st, uuid.MustParse("01940000-0000-7000-8000-000000000002"), "home", now.Add(-time.Hour), []string{"recent"})
		seedHostRun(GinkgoT(), st, uuid.MustParse("01940000-0000-7000-8000-000000000003"), "edge", now.Add(-72*time.Hour), []string{"old"})

		removed, err := st.PruneHosts(ctx, "home", 24*time.Hour)
		Expect(err).ToNot(HaveOccurred())
		Expect(removed).To(Equal(int64(1)))

		hosts, err := st.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(2))
		for _, h := range hosts {
			Expect(h.Project == "home" && h.Name == "old").To(BeFalse(), "stale home host was not removed")
		}

		// The removed host's per-host recaps and task history are gone, but the
		// edge host with the same name keeps its own history.
		hostRuns, err := st.HostRuns(ctx, "old", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).To(HaveLen(1))
		Expect(hostRuns[0].Project).To(Equal("edge"))
		changes, err := st.HostChanges(ctx, "old", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(1))
		Expect(changes[0].Project).To(Equal("edge"))

		// A disabled policy never deletes anything.
		before, _ := st.ListHosts(ctx)
		removed, err = st.PruneHosts(ctx, "home", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(removed).To(BeZero())
		after, _ := st.ListHosts(ctx)
		Expect(after).To(HaveLen(len(before)))
	})
})
