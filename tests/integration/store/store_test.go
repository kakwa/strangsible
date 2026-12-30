package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestStoreIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Store Integration Suite")
}

func openStore(t GinkgoTInterface) *store.DB {
	t.Helper()
	return testutil.OpenDB(t, "store")
}

// seedRunProjects syncs the projects and playbooks the run-recording specs
// save runs against. SaveRun resolves both by name, so every name a spec
// uses needs a row before its first SaveRun.
func seedRunProjects(t GinkgoTInterface, d *store.DB) {
	t.Helper()
	Expect(d.SyncProjects(context.Background(), []cfg.ProjectConfig{
		{Name: "home", Path: "/tmp/home", Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Inventory: "inventory.ini"},
			{Name: "site.yml", Inventory: "inventory.ini"},
			{Name: "common.yml", Inventory: "inventory.ini"},
			{Name: "retry.yml", Inventory: "inventory.ini"},
		}},
		{Name: "other", Path: "/tmp/other", Playbooks: []cfg.PlaybookConfig{
			{Name: "site.yml", Inventory: "inventory.ini"},
		}},
		{Name: "edge", Path: "/tmp/edge", Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Inventory: "inventory.ini"},
		}},
	})).To(Succeed())
}

func testRun(project, playbook string, finished time.Time) store.RunRecord {
	started := finished.Add(-time.Duration(len(playbook)) * time.Second)
	return store.RunRecord{
		Project:      project,
		Playbook:     playbook,
		StartedAt:    started,
		FinishedAt:   finished,
		DurationMS:   int64(len(playbook) * 1000),
		ExitCode:     0,
		Success:      true,
		Hosts:        2,
		ChangedHosts: 1,
		FailedHosts:  0,
	}
}

var _ = Describe("Run records", func() {
	It("saves a run and serves run, host and task queries", func() {
		ctx := context.Background()
		s := openStore(GinkgoT())
		defer s.Close()
		seedRunProjects(GinkgoT(), s)

		t1 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		t2 := t1.Add(time.Hour)

		in := store.RunInput{
			Run: testRun("home", "site.yml", t1),
			Hosts: []store.HostRunRecord{
				{Project: "home", Host: "h1", Status: "changed", Ok: 10, Changed: 2},
				{Project: "home", Host: "h2", Status: "ok", Ok: 10},
			},
			Tasks: []store.TaskStateRecord{
				{Project: "home", Host: "h1", Task: "Install nginx", Status: "changed", LastDiff: "-a\n+b"},
				{Project: "home", Host: "h1", Task: "Start nginx", Status: "ok"},
			},
		}
		Expect(s.SaveRun(ctx, in)).To(Succeed())

		runs, err := s.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].ID).ToNot(Equal(uint64(0)))
		full, err := s.Run(ctx, runs[0].ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(full.ID).To(Equal(runs[0].ID))
		_, err = s.Run(ctx, uuid.MustParse("00000000-0000-7000-8000-000000000999"))
		Expect(err).To(MatchError(store.ErrNotFound))

		// Only hosts seen in the recap exist; h3 never ran, so it has no row.
		hosts, err := s.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(2))
		byName := map[string]store.HostRecord{}
		for _, h := range hosts {
			byName[h.Name] = h
		}
		Expect(byName["h1"].LastStatus).To(Equal("changed"))
		Expect(byName["h1"].LastChangeAt).ToNot(BeNil())
		// LastChangeAt comes back in the database's location; compare instants,
		// not representations.
		Expect(byName["h1"].LastChangeAt.Equal(t1)).To(BeTrue())
		Expect(byName["h1"].LastRun).ToNot(BeNil())
		Expect(byName["h1"].LastRun.RunID).To(Equal(runs[0].ID))
		Expect(byName["h1"].LastRun.Playbook).To(Equal("site.yml"))
		Expect(byName["h1"].LastRuns["site.yml"].RunID).To(Equal(runs[0].ID))
		_, ok := byName["h3"]
		Expect(ok).To(BeFalse())

		hostRuns, err := s.HostRuns(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).To(HaveLen(1))
		Expect(hostRuns[0].Status).To(Equal("changed"))
		Expect(hostRuns[0].Changed).To(Equal(2))
		Expect(hostRuns[0].RunID).To(Equal(runs[0].ID))
		Expect(hostRuns[0].Playbook).To(Equal("site.yml"))

		changes, err := s.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(2))
		// Both tasks carry the same run timestamp, so their relative order is
		// unspecified; find the changed task by name instead of by position.
		var install *store.TaskStateRecord
		for i := range changes {
			if changes[i].Task == "Install nginx" {
				install = &changes[i]
			}
		}
		Expect(install).ToNot(BeNil())
		Expect(install.LastDiff).To(Equal("-a\n+b"))

		history, err := s.RunTasks(ctx, runs[0].ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(history).To(HaveLen(2))
		Expect(history[0].Task).To(Equal("Install nginx"))
		Expect(history[0].Status).To(Equal("changed"))
		Expect(history[0].Diff).To(Equal("-a\n+b"))
		Expect(history[0].RunID).To(Equal(runs[0].ID))
		_, err = s.RunTasks(ctx, uuid.MustParse("00000000-0000-7000-8000-000000000999"))
		Expect(err).To(MatchError(store.ErrNotFound))

		// A host sharing a prefix must not leak its task states.
		in2 := store.RunInput{
			Run:   testRun("home", "site.yml", t2),
			Hosts: []store.HostRunRecord{{Project: "home", Host: "h10", Status: "ok", Ok: 1}},
			Tasks: []store.TaskStateRecord{{Project: "home", Host: "h10", Task: "Install nginx", Status: "changed", LastDiff: "x"}},
		}
		Expect(s.SaveRun(ctx, in2)).To(Succeed())
		run2, err := s.ListRuns(ctx, 1)
		Expect(err).ToNot(HaveOccurred())
		Expect(run2).To(HaveLen(1))
		history2, err := s.RunTasks(ctx, run2[0].ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(history2).To(HaveLen(1))
		Expect(history2[0].Host).To(Equal("h10"))
		changes, err = s.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(2))
		for _, c := range changes {
			Expect(c.Host).To(Equal("h1"))
		}

		// The same host name in another project is a distinct host: host runs and
		// task states stay scoped per project.
		in3 := store.RunInput{
			Run:   testRun("other", "site.yml", t2.Add(time.Second)),
			Hosts: []store.HostRunRecord{{Project: "other", Host: "h1", Status: "ok", Ok: 3}},
			Tasks: []store.TaskStateRecord{{Project: "other", Host: "h1", Task: "Reboot", Status: "changed", LastDiff: "y"}},
		}
		Expect(s.SaveRun(ctx, in3)).To(Succeed())
		hosts, err = s.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(4))
		hostRuns, err = s.HostRuns(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).To(HaveLen(2))
		targetsSeen := map[string]bool{}
		for _, hr := range hostRuns {
			targetsSeen[hr.Project] = true
		}
		Expect(targetsSeen["home"]).To(BeTrue())
		Expect(targetsSeen["other"]).To(BeTrue())
		changes, err = s.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(3))

		// The saved runs are still queryable through ListRuns after the pruning
		// and project-scoping checks above.
		runs, err = s.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(3))
		byTarget := map[string]int{}
		for _, r := range runs {
			byTarget[r.Project]++
		}
		Expect(byTarget["home"]).To(Equal(2))
		Expect(byTarget["other"]).To(Equal(1))
	})
})

var _ = Describe("Host facts", func() {
	It("refreshes facts only when present in the recap", func() {
		ctx := context.Background()
		s := openStore(GinkgoT())
		defer s.Close()
		seedRunProjects(GinkgoT(), s)

		facts := json.RawMessage(`{"ansible_hostname":"web1"}`)
		in := store.RunInput{
			Run:   testRun("home", "site.yml", time.Now().UTC()),
			Hosts: []store.HostRunRecord{{Host: "web1", Status: "ok", Ok: 1}},
			Facts: map[string]json.RawMessage{"web1": facts},
		}
		Expect(s.SaveRun(ctx, in)).To(Succeed())
		host := func() store.HostRecord {
			GinkgoT().Helper()
			hosts, err := s.ListHosts(ctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(hosts).To(HaveLen(1))
			return hosts[0]
		}
		testutil.AssertJSONEqual(GinkgoT(), host().Facts, facts)

		in.Run = testRun("home", "site.yml", time.Now().UTC().Add(time.Hour))
		in.Facts = nil
		Expect(s.SaveRun(ctx, in)).To(Succeed())
		testutil.AssertJSONEqual(GinkgoT(), host().Facts, facts)

		updated := json.RawMessage(`{"ansible_hostname":"web1","os":"linux"}`)
		in.Run = testRun("home", "site.yml", time.Now().UTC().Add(2*time.Hour))
		in.Facts = map[string]json.RawMessage{"web1": updated}
		Expect(s.SaveRun(ctx, in)).To(Succeed())
		testutil.AssertJSONEqual(GinkgoT(), host().Facts, updated)
	})
})

var _ = Describe("Host last runs", func() {
	It("tracks the last run per playbook and overall", func() {
		ctx := context.Background()
		s := openStore(GinkgoT())
		defer s.Close()
		seedRunProjects(GinkgoT(), s)

		t1 := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
		t2 := t1.Add(time.Hour)
		for _, in := range []store.RunInput{
			{
				Run:   testRun("home", "site.yml", t1),
				Hosts: []store.HostRunRecord{{Host: "web1", Status: "ok", Ok: 1}},
			},
			{
				Run:   testRun("home", "common.yml", t2),
				Hosts: []store.HostRunRecord{{Host: "web1", Status: "changed", Changed: 2}},
			},
		} {
			Expect(s.SaveRun(ctx, in)).To(Succeed())
		}

		hosts, err := s.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(1))
		record := hosts[0]
		Expect(record.LastRuns).To(HaveLen(2))
		Expect(record.LastRuns["site.yml"].Status).To(Equal("ok"))
		Expect(record.LastRuns["common.yml"].Status).To(Equal("changed"))
		Expect(record.LastRun).ToNot(BeNil())
		Expect(record.LastRun.Playbook).To(Equal("common.yml"))
		Expect(record.LastRun.Changed).To(Equal(2))
		Expect(record.LastRun.DurationMS).To(Equal(int64(len("common.yml") * 1000)))
	})
})

var _ = Describe("Empty result sets", func() {
	It("returns non-nil empty slices for an empty store", func() {
		ctx := context.Background()
		s := openStore(GinkgoT())
		defer s.Close()

		hostRuns, err := s.HostRuns(ctx, "missing", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).ToNot(BeNil())
		changes, err := s.HostChanges(ctx, "missing", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).ToNot(BeNil())
		runs, err := s.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).ToNot(BeNil())
		hosts, err := s.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).ToNot(BeNil())
	})
})
