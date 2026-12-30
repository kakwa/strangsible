package ansible_playbook_wrapper_test

import (
	"context"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// openDBWithDSN opens a private PostgreSQL database and also returns its DSN,
// so a test can inspect the GORM tables directly.
func openDBWithDSN(t GinkgoTInterface, label string) (*store.DB, string) {
	t.Helper()
	dsn := testutil.TestDSN(t, label)
	d, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("store.Open() error: %v", err)
	}
	return d, dsn
}

// The Ansible applier persists its outcome through store.Store into the
// existing run-history tables. River is not involved and never owns job results.
var _ = Describe("Ansible", func() {
	It("persists the run outcome into the GORM run-history tables", func() {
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
		st, dsn := openDBWithDSN(GinkgoT(), "applier-results")
		defer st.Close()
		ctx := context.Background()
		syncTargets(GinkgoT(), st, testTarget(GinkgoT().TempDir()))
		sqlDB := testutil.SQLDB(GinkgoT(), dsn)

		apr := ansible_playbook_wrapper.NewAnsible(
			[]cfg.ProjectConfig{testTarget(GinkgoT().TempDir())},
			executorFunc(func(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
				return result, nil
			}),
			st, zap.NewNop(),
		)
		Expect(apr.Trigger(ctx, "prod", "site")).ToNot(HaveOccurred())

		var runID uuid.UUID
		Expect(sqlDB.QueryRowContext(ctx, `SELECT id FROM playbook_runs WHERE project = $1 AND playbook = $2`, "prod", "site").Scan(&runID)).ToNot(HaveOccurred())
		for _, tc := range []struct {
			table string
			where string
		}{
			{"host_runs", "run_id"},
			{"task_runs", "run_id"},
		} {
			var count int
			Expect(sqlDB.QueryRowContext(ctx,
				`SELECT count(*) FROM `+tc.table+` WHERE `+tc.where+` = $1`, runID).Scan(&count)).ToNot(HaveOccurred())
			Expect(count).To(Equal(1))
		}
	})
})
