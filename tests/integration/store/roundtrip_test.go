package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// openTestDB opens a private PostgreSQL database for one test. Tests skip
// unless STRANGSIBLE_TEST_DSN is set.
func openTestDB(t GinkgoTInterface) (*store.DB, string) {
	t.Helper()
	dsn := testutil.TestDSN(t, "db")
	d, err := store.Open(context.Background(), dsn)
	Expect(err).ToNot(HaveOccurred())
	return d, dsn
}

// lookupRunID returns the ID of the saved run with the given playbook. It
// exists because SaveRun assigns the run ID on its own copy, so the caller's
// record does not carry it back.
func lookupRunID(t GinkgoTInterface, d *store.DB, playbook string) uuid.UUID {
	t.Helper()
	runs, err := d.ListRuns(context.Background(), 100)
	Expect(err).ToNot(HaveOccurred())
	for _, r := range runs {
		if r.Playbook == playbook {
			return r.ID
		}
	}
	Fail(fmt.Sprintf("no saved run for playbook %q", playbook))
	return uuid.Nil
}

var _ = Describe("Run round trip", func() {
	It("saves a run and reads it back through all query paths", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), d)

		t1 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		t2 := t1.Add(time.Hour)

		in := store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "site.yml",
				StartedAt: t1.Add(-30 * time.Second), FinishedAt: t1,
				DurationMS: 30000, ExitCode: 0, Success: true, Hosts: 2, ChangedHosts: 1,
			},
			Hosts: []store.HostRunRecord{
				{Project: "home", Host: "h1", Status: "changed", Ok: 10, Changed: 2},
				{Project: "home", Host: "h2", Status: "ok", Ok: 10},
			},
			Tasks: []store.TaskStateRecord{
				{Host: "h1", Task: "Install nginx", Status: "changed", LastRunAt: t1, LastDiff: "-a\n+b"},
				{Host: "h1", Task: "Start nginx", Status: "ok", LastRunAt: t1},
			},
			Facts: map[string]json.RawMessage{"h1": []byte(`{"ansible_hostname":"h1"}`)},
		}
		Expect(d.SaveRun(ctx, in)).To(Succeed())

		runs, err := d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].ID).ToNot(Equal(uuid.Nil))
		full, err := d.Run(ctx, runs[0].ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(full.ExitCode).To(Equal(0))
		Expect(full.Success).To(BeTrue())
		_, err = d.Run(ctx, uuid.MustParse("00000000-0000-7000-8000-000000999999"))
		Expect(err).To(HaveOccurred())

		// Only hosts seen in the recap exist; h3 never ran, so it has no row.
		hosts, err := d.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(2))
		byName := map[string]store.HostRecord{}
		for _, h := range hosts {
			byName[h.Name] = h
		}
		Expect(byName["h1"].LastStatus).To(Equal("changed"))
		testutil.AssertJSONEqual(GinkgoT(), byName["h1"].Facts, []byte(`{"ansible_hostname":"h1"}`))
		_, ok := byName["h3"]
		Expect(ok).To(BeFalse())

		hostRuns, err := d.HostRuns(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).To(HaveLen(1))
		Expect(hostRuns[0].RunID).To(Equal(runs[0].ID))
		Expect(hostRuns[0].Playbook).To(Equal("site.yml"))
		Expect(hostRuns[0].Status).To(Equal("changed"))
		Expect(hostRuns[0].StartedAt).To(BeTemporally("==", t1.Add(-30*time.Second)))

		changes, err := d.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(2))
		var install *store.TaskStateRecord
		for i := range changes {
			if changes[i].Task == "Install nginx" {
				install = &changes[i]
			}
		}
		Expect(install).ToNot(BeNil())
		Expect(install.LastDiff).To(Equal("-a\n+b"))
		Expect(install.LastChangedAt).ToNot(BeNil())

		taskHistory, err := d.RunTasks(ctx, runs[0].ID)
		Expect(err).ToNot(HaveOccurred())
		Expect(taskHistory).To(HaveLen(2))
		Expect(taskHistory[0].Host).To(Equal("h1"))
		Expect(taskHistory[0].Task).To(Equal("Install nginx"))
		Expect(taskHistory[0].Status).To(Equal("changed"))
		Expect(taskHistory[0].Diff).To(Equal("-a\n+b"))
		Expect(taskHistory[0].RunID).To(Equal(runs[0].ID))
		_, err = d.RunTasks(ctx, uuid.MustParse("00000000-0000-7000-8000-000000999999"))
		Expect(err).To(HaveOccurred())

		// A second run must not duplicate host-run rows.
		in2 := store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "site.yml",
				StartedAt: t2.Add(-10 * time.Second), FinishedAt: t2,
				DurationMS: 10000, ExitCode: 0, Success: true, Hosts: 1,
			},
			// h1 is absent from the recap, so its stored state is left as-is.
			Hosts: []store.HostRunRecord{{Project: "home", Host: "h2", Status: "ok", Ok: 5}},
		}
		Expect(d.SaveRun(ctx, in2)).To(Succeed())

		// h1 was not recap'd in run 2, so its stored state stays at run 1.
		hosts, _ = d.ListHosts(ctx)
		byName = map[string]store.HostRecord{}
		for _, h := range hosts {
			byName[h.Name] = h
		}
		h1 := byName["h1"]
		Expect(h1.LastRunAt).To(BeTemporally("==", t1))
		Expect(h1.LastStatus).To(Equal("changed"))

		// The same host name in another project is a distinct host.
		in3 := store.RunInput{
			Run: store.RunRecord{
				Project: "other", Playbook: "site.yml",
				StartedAt: t2.Add(-5 * time.Second), FinishedAt: t2,
				DurationMS: 5000, ExitCode: 0, Success: true, Hosts: 1,
			},
			Hosts: []store.HostRunRecord{{Project: "other", Host: "h1", Status: "ok", Ok: 3}},
		}
		Expect(d.SaveRun(ctx, in3)).To(Succeed())

		hosts, _ = d.ListHosts(ctx)
		Expect(hosts).To(HaveLen(3))
		byTarget := map[string]int{}
		for _, h := range hosts {
			byTarget[h.Project+"/"+h.Name]++
		}
		Expect(byTarget["home/h1"]).To(Equal(1))
		Expect(byTarget["other/h1"]).To(Equal(1))

		hostRuns, err = d.HostRuns(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(hostRuns).To(HaveLen(2))
		targetsSeen := map[string]bool{}
		for _, hr := range hostRuns {
			targetsSeen[hr.Project] = true
		}
		Expect(targetsSeen["home"]).To(BeTrue())
		Expect(targetsSeen["other"]).To(BeTrue())

		// All three saved runs remain visible through ListRuns, including the one
		// in the other project.
		runs, err = d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(3))
		byPlaybook := map[string]int{}
		for _, r := range runs {
			byPlaybook[r.Project+"/"+r.Playbook]++
		}
		Expect(byPlaybook["home/site.yml"]).To(Equal(2))
		Expect(byPlaybook["other/site.yml"]).To(Equal(1))
	})

	// TestDBRunUnreachableHosts pins that the run-level unreachable count is
	// persisted by both SaveRun paths: the direct insert and the finalization of
	// a run created earlier with CreateRun (the normal queue flow).
	It("persists the run-level unreachable count on both save paths", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), d)
		finished := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

		// Direct save: the run row is inserted with the count in one go. SaveRun
		// assigns the ID on its own copy, so the caller looks the run up.
		direct := store.RunRecord{
			Project: "home", Playbook: "site.yml",
			StartedAt: finished.Add(-time.Minute), FinishedAt: finished,
			ExitCode: 4, Success: false, Hosts: 2, UnreachableHosts: 2,
		}
		Expect(d.SaveRun(ctx, store.RunInput{Run: direct})).To(Succeed())
		got, err := d.Run(ctx, lookupRunID(GinkgoT(), d, "site.yml"))
		Expect(err).ToNot(HaveOccurred())
		Expect(got.UnreachableHosts).To(Equal(2))
		Expect(got.Hosts).To(Equal(2))
		Expect(got.FailedHosts).To(Equal(0))

		// Finalized save: the same run ID is saved again with a new outcome.
		// The update path must write the zero-valued counter as well, so a
		// retried run that became reachable clears the earlier count.
		first := store.RunRecord{
			Project: "home", Playbook: "retry.yml",
			StartedAt: finished.Add(-2 * time.Minute), FinishedAt: finished,
			ExitCode: 4, Success: false, Hosts: 1, UnreachableHosts: 1,
		}
		Expect(d.SaveRun(ctx, store.RunInput{
			Run:   first,
			Hosts: []store.HostRunRecord{{Project: "home", Host: "h1", Status: "unreachable", Unreachable: 1}},
		})).To(Succeed())
		firstID := lookupRunID(GinkgoT(), d, "retry.yml")
		retry := store.RunRecord{
			ID: firstID, Project: "home", Playbook: "retry.yml",
			StartedAt: finished.Add(-time.Minute), FinishedAt: finished,
			DurationMS: 1000, Success: true, Hosts: 1,
		}
		Expect(d.SaveRun(ctx, store.RunInput{
			Run:   retry,
			Hosts: []store.HostRunRecord{{Project: "home", Host: "h1", Status: "ok", Ok: 3}},
		})).To(Succeed())
		got, err = d.Run(ctx, firstID)
		Expect(err).ToNot(HaveOccurred())
		Expect(got.UnreachableHosts).To(Equal(0))
		Expect(got.Success).To(BeTrue())
	})

	It("keeps one task row per run and one latest state per host", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()
		ctx := context.Background()
		seedRunProjects(GinkgoT(), d)
		base := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

		for i, status := range []string{"changed", "ok"} {
			in := store.RunInput{
				Run: store.RunRecord{
					Project: "home", Playbook: "site.yml",
					StartedAt:  base.Add(time.Duration(i) * time.Hour),
					FinishedAt: base.Add(time.Duration(i)*time.Hour + time.Minute),
					Success:    true, Hosts: 1,
				},
				Hosts: []store.HostRunRecord{{Project: "home", Host: "h1", Status: status, Ok: 1}},
				Tasks: []store.TaskStateRecord{{
					Project: "home", Host: "h1", Task: "Install nginx", Status: status,
					LastDiff: "diff-" + status,
				}},
			}
			Expect(d.SaveRun(ctx, in)).To(Succeed())
		}

		runs, err := d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		for _, run := range runs {
			history, err := d.RunTasks(ctx, run.ID)
			Expect(err).ToNot(HaveOccurred())
			Expect(history).To(HaveLen(1))
			Expect(history[0].RunID).To(Equal(run.ID))
			Expect(history[0].Task).To(Equal("Install nginx"))
			Expect(history[0].Diff).ToNot(BeEmpty())
		}
		changes, err := d.HostChanges(ctx, "h1", 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(changes).To(HaveLen(1))
	})
})
