package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func assertContains(t GinkgoTInterface, got, want string) {
	t.Helper()
	// PostgreSQL's jsonb output inserts spaces after colons and commas.
	compact := strings.NewReplacer(": ", ":", ", ", ",").Replace(got)
	Expect(strings.Contains(compact, want)).To(BeTrue(), "json %q does not contain %q", got, want)
}

var _ = Describe("Schema", func() {
	// TestProjectSchema checks that project.yml is mirrored into the
	// projects table, that a reload overwrites the previous content and that
	// the retired membership tables are not created.
	It("mirrors project.yml into the projects table and does not create membership tables", func() {
		ctx := context.Background()
		dsn := testutil.TestDSN(GinkgoT(), "schema")
		d, err := store.Open(ctx, dsn)
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)

		projects := []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home", Schedule: "@every 1m",
			Playbooks: []cfg.PlaybookConfig{{Name: "site", Options: cfg.PlaybookOptions{User: "root"}}},
		}}
		Expect(d.SyncProjects(ctx, projects)).To(Succeed())

		var path, options, settings string
		Expect(conn.QueryRow(`SELECT path, options::text, settings::text
			FROM projects WHERE name = 'home'`).Scan(&path, &options, &settings)).To(Succeed())
		Expect(path).To(Equal("/tmp/home"))
		assertContains(GinkgoT(), options, `"User":"root"`)
		assertContains(GinkgoT(), settings, `"path":"/tmp/home"`)

		// The playbooks live in their own table now, one row per configured
		// playbook of the project.
		var pbName string
		Expect(conn.QueryRow(`SELECT p.name FROM playbooks p
			JOIN projects c ON c.id = p.project_id
			WHERE c.name = 'home'`).Scan(&pbName)).To(Succeed())
		Expect(pbName).To(Equal("site"))

		// A second load overwrites the row rather than appending to it, and
		// drops the playbooks the file no longer configures.
		projects[0].Path = "/tmp/other"
		projects[0].Playbooks = nil
		Expect(d.SyncProjects(ctx, projects)).To(Succeed())
		Expect(conn.QueryRow(`SELECT path FROM projects WHERE name = 'home'`).
			Scan(&path)).To(Succeed())
		Expect(path).To(Equal("/tmp/other"))
		var count int
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM playbooks p
			JOIN projects c ON c.id = p.project_id
			WHERE c.name = 'home'`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
		// The project membership layer is gone: there is no project_members
		// table left.
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM information_schema.tables
			WHERE table_name = 'project_members'`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
		// The DB group layer is gone: roles are resolved from configuration, so
		// there is no group table left.
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM information_schema.tables
			WHERE table_name IN ('groups', 'group_users')`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
		// The org layer is gone: no orgs table.
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM information_schema.tables
			WHERE table_name IN ('orgs', 'org_users', 'org_groups')`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())

		// Removing a project from the file removes its database row.
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "new", Path: "/tmp/new"}})).To(Succeed())
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM projects WHERE name = 'home'`).Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})

	// TestHostAndRunSchema checks the context key of hosts, the jsonb facts
	// column, the per-host run rows with their recap counters and the append-only
	// per-run task results.
	It("stores host context keys, jsonb facts, recap counters and append-only task results", func() {
		ctx := context.Background()
		dsn := testutil.TestDSN(GinkgoT(), "schema-runs")
		d, err := store.Open(ctx, dsn)
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()
		conn := testutil.SQLDB(GinkgoT(), dsn)

		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site.yml", Playbook: "site.yml", Inventory: "inventory.ini"},
				{Name: "other.yml", Playbook: "other.yml", Inventory: "inventory.ini"},
			},
		}})).To(Succeed())

		save := func(playbook string, finished time.Time) {
			GinkgoT().Helper()
			Expect(d.SaveRun(ctx, store.RunInput{
				Run: store.RunRecord{
					Project: "home", Playbook: playbook,
					Check: true, StartedAt: finished.Add(-time.Minute), FinishedAt: finished,
				},
				Hosts: []store.HostRunRecord{{Host: "web1", Status: "changed", Ok: 2, Changed: 1}},
				Tasks: []store.TaskStateRecord{{Host: "web1", Task: "install nginx", Status: "changed"}},
				Facts: map[string]json.RawMessage{"web1": json.RawMessage(`{"os":"linux"}`)},
			})).To(Succeed())
		}
		now := time.Now().UTC()
		save("site.yml", now)
		save("other.yml", now.Add(time.Hour))

		var contexts, linked, hostRuns int
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM hosts WHERE name = 'web1'`).Scan(&contexts)).To(Succeed())
		Expect(contexts).To(Equal(2))
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM hosts h
			JOIN playbooks p ON p.id = h.playbook_id
			JOIN projects c ON c.id = p.project_id
			WHERE h.name = 'web1' AND c.name = 'home'`).Scan(&linked)).To(Succeed())
		Expect(linked).To(Equal(2))
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM host_runs hr
			JOIN hosts h ON h.id = hr.host_id
			JOIN playbook_runs r ON r.id = hr.run_id
			WHERE h.name = 'web1' AND r."check" = true`).Scan(&hostRuns)).To(Succeed())
		Expect(hostRuns).To(Equal(2))

		// The recap counters are plain columns of host_runs.
		var status, facts string
		var changed int
		Expect(conn.QueryRow(`SELECT hr.status, hr.changed, h.facts::text FROM host_runs hr
			JOIN hosts h ON h.id = hr.host_id
			JOIN playbooks p ON p.id = h.playbook_id
			WHERE p.playbook = 'site.yml'`).Scan(&status, &changed, &facts)).To(Succeed())
		Expect(status).To(Equal("changed"))
		Expect(changed).To(Equal(1))
		testutil.AssertJSONEqual(GinkgoT(), json.RawMessage(facts), json.RawMessage(`{"os":"linux"}`))

		// task_runs is append-only: the same task name reappears in every
		// run of the host's context.
		var taskRows int
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM task_runs tr
			JOIN hosts h ON h.id = tr.host_id
			WHERE h.name = 'web1' AND tr.task = 'install nginx'`).Scan(&taskRows)).To(Succeed())
		Expect(taskRows).To(Equal(2))

		// check is a run-level column on playbook_runs, not repeated per host row.
		var checked int
		Expect(conn.QueryRow(`SELECT COUNT(*) FROM playbook_runs WHERE "check" = true`).Scan(&checked)).To(Succeed())
		Expect(checked).To(Equal(2))
	})
})
