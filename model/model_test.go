package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	cfg "github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestModel(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Model Suite")
}

var _ = Describe("Open", func() {
	// WithQueryLogger installs the zap-backed logger on the gorm handle:
	// opening a store (which migrates the schema) must emit SQL entries into
	// the buffer the logger writes to.
	It("routes SQL through the query logger", func() {
		var buf bytes.Buffer
		core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&buf), zapcore.DebugLevel)
		lg := zap.New(core)

		d, err := Open(context.Background(), filepath.Join(GinkgoT().TempDir(), "strangsible.db"), WithQueryLogger(lg))
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()

		out := buf.String()
		Expect(out).To(Or(ContainSubstring("CREATE TABLE"), ContainSubstring("SELECT")))
	})

	// A store opened without a query logger must not log SQL (the legacy
	// silent behavior tests rely on).
	It("is silent without a query logger", func() {
		// A no-op component logger keeps Open's own messages quiet; the query
		// logger is left unset so gorm falls back to its silent default.
		var buf bytes.Buffer
		core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&buf), zapcore.DebugLevel)
		d, err := Open(context.Background(), filepath.Join(GinkgoT().TempDir(), "strangsible.db"), WithLogger(zap.New(core)))
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()

		got := strings.ToLower(buf.String())
		Expect(got).ToNot(Or(ContainSubstring("create table"), ContainSubstring("select")))
	})
})

var _ = Describe("encodeValues", func() {
	var d DB

	It("keeps short lists untouched", func() {
		_, got, err := d.encodeValues("s", []string{"v1", "v2"})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal([]string{"v1", "v2"}))
	})

	It("evicts the oldest values beyond the bound", func() {
		values := make([]string, 0, 15)
		for i := 1; i <= 15; i++ {
			values = append(values, "v"+strconv.Itoa(i))
		}
		_, got, err := d.encodeValues("s", values)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(HaveLen(MaxSecretValues))
		// FIFO: the five oldest values were evicted, the newest last.
		Expect(got).To(Equal([]string{"v6", "v7", "v8", "v9", "v10", "v11", "v12", "v13", "v14", "v15"}))
	})

	It("handles an empty list", func() {
		_, got, err := d.encodeValues("s", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeEmpty())
	})
})

var _ = Describe("dialectorFor", func() {
	cases := []struct {
		dsn  string
		name string
		err  string // expected error substring; empty means success
	}{
		{"postgres://user:pass@host:5432/db", "postgres", ""},
		{"postgresql://user@host/db", "postgres", ""},
		{"POSTGRES://host/db", "postgres", ""},
		{"/var/lib/strangsible/strangsible.db", "sqlite", ""},
		{"./data.db", "sqlite", ""},
		{"file:/var/lib/strangsible/strangsible.db", "sqlite", ""},
		{"sqlite:///var/lib/strangsible/strangsible.db", "sqlite", ""},
		{"sqlite3://./data.db", "sqlite", ""},
		{"", "", "empty"},
		{"   ", "", "empty"},
	}
	for _, c := range cases {
		It(fmt.Sprintf("resolves %q", c.dsn), func() {
			d, err := dialectorFor(c.dsn)
			if c.err != "" {
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(c.err))
				return
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(d.name).To(Equal(c.name))
			Expect(d.open).ToNot(BeNil())
		})
	}
})

// SQLite round trip exercises the Store surface on a temporary SQLite file,
// the backend a bare file DSN selects. It covers the queries rewritten to be
// dialect-portable (ListHosts, HostRuns), jsonb-as-BLOB columns, the host
// state and pruning paths, and unique-constraint translation to
// gorm.ErrDuplicatedKey.
var _ = Describe("SQLite round trip", func() {
	It("round-trips runs, hosts, tasks and pruning", func() {
		path := filepath.Join(GinkgoT().TempDir(), "strangsible.db")
		d, err := Open(context.Background(), path)
		Expect(err).ToNot(HaveOccurred(), "Open(%q)", path)
		defer d.Close()

		ctx := context.Background()
		// PruneHosts cuts against the real clock, so the fixtures must be
		// relative to now: every host ends up stale (older than the hour-long
		// delay) by the time the test prunes.
		now := time.Now().UTC()
		t1 := now.Add(-72 * time.Hour)
		t2 := t1.Add(24 * time.Hour)
		t3 := t2.Add(24 * time.Hour)

		// Unique-constraint translation must hold on SQLite as on PostgreSQL.
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "acme"}, {Name: "home"}})).ToNot(HaveOccurred())
		_, err = d.ProjectID(ctx, "acme")
		Expect(err).ToNot(HaveOccurred())
		err = d.gdb.WithContext(ctx).Create(&Project{Name: "acme"}).Error
		Expect(errors.Is(err, gorm.ErrDuplicatedKey)).To(BeTrue())

		save := func(rec RunRecord, hosts []HostRunRecord, tasks []TaskStateRecord,
			facts map[string]json.RawMessage) (uuid.UUID, error) {
			// The queue worker finalizes runs; mark them completed so retention
			// may consider them.
			rec.StartedAt = rec.FinishedAt.Add(-10 * time.Second)
			rec.State = RunStateCompleted
			in := RunInput{Run: rec, Hosts: hosts, Tasks: tasks, Facts: facts}
			if err := d.CreateRun(ctx, &in.Run); err != nil {
				return uuid.Nil, err
			}
			pid, err := d.ProjectID(ctx, rec.Project)
			if err != nil {
				return uuid.Nil, err
			}
			if err := ensurePlaybook(d.gdb.WithContext(ctx), pid, rec.Playbook, ""); err != nil {
				return uuid.Nil, err
			}
			if err := d.SaveRun(ctx, in); err != nil {
				return uuid.Nil, err
			}
			return in.Run.ID, nil
		}

		// Run 1: two hosts in one context.
		r1, err := save(
			RunRecord{Project: "home", Playbook: "site.yml",
				FinishedAt: t1, DurationMS: 10000, ExitCode: 0, Success: true,
				Hosts: 2, ChangedHosts: 1},
			[]HostRunRecord{
				{Project: "home", Host: "web1", Status: "changed", Ok: 10, Changed: 3},
				{Project: "home", Host: "db1", Status: "ok", Ok: 10},
			},
			[]TaskStateRecord{
				{Project: "home", Host: "web1", Task: "install nginx", Status: "changed", LastRunAt: t1, LastDiff: "+nginx"},
				{Project: "home", Host: "db1", Task: "start postgres", Status: "ok", LastRunAt: t1},
			},
			map[string]json.RawMessage{"web1": json.RawMessage(`{"os":"linux"}`)},
		)
		Expect(err).ToNot(HaveOccurred(), "save run 1")

		// Run 2: same hostname, different playbook context, with refreshed facts.
		r2, err := save(
			RunRecord{Project: "home", Playbook: "site2.yml",
				FinishedAt: t2, DurationMS: 5000, ExitCode: 0, Success: true, Hosts: 1},
			[]HostRunRecord{{Project: "home", Host: "web1", Status: "ok", Ok: 5}},
			nil,
			map[string]json.RawMessage{"web1": json.RawMessage(`{"os":"linux","kernel":"6.1"}`)},
		)
		Expect(err).ToNot(HaveOccurred(), "save run 2")

		// Run 3: back in run 1's context; only db1 answers the recap, so web1's
		// state is left untouched.
		r3, err := save(
			RunRecord{Project: "home", Playbook: "site.yml",
				FinishedAt: t3, DurationMS: 7000, ExitCode: 2, Success: false,
				Hosts: 1, FailedHosts: 1},
			[]HostRunRecord{{Project: "home", Host: "db1", Status: "failed", Ok: 4, Failed: 1}},
			[]TaskStateRecord{
				{Project: "home", Host: "db1", Task: "migrate schema", Status: "failed", LastRunAt: t3, LastError: "boom"},
			},
			nil,
		)
		Expect(err).ToNot(HaveOccurred(), "save run 3")

		runs, err := d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(3))
		Expect(runs[0].ID).To(Equal(r3))
		Expect(runs[2].ID).To(Equal(r1))
		full, err := d.Run(ctx, r1)
		Expect(err).ToNot(HaveOccurred())
		Expect(full.ID).To(Equal(r1))

		hosts, err := d.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(HaveLen(2)) // one row per project+hostname
		byName := map[string]HostRecord{}
		for _, h := range hosts {
			Expect(h.Project).To(Equal("home"))
			byName[h.Name] = h
		}
		web1, ok := byName["web1"]
		Expect(ok).To(BeTrue())
		Expect(web1.LastRunAt.Equal(t2)).To(BeTrue()) // latest appearance (run 2)
		Expect(web1.LastStatus).To(Equal("ok"))
		// Facts live on the latest row, i.e. the one run 2 wrote.
		Expect(string(web1.Facts)).To(Equal(`{"os":"linux","kernel":"6.1"}`))
		db1, ok := byName["db1"]
		Expect(ok).To(BeTrue())
		Expect(db1.LastRunAt.Equal(t3)).To(BeTrue())
		Expect(db1.LastStatus).To(Equal("failed"))
		Expect(db1.Facts).To(BeEmpty())

		// Two context rows share the hostname; the run history must list each run
		// once, newest first, without duplicates.
		webRuns, err := d.HostRuns(ctx, "web1", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(webRuns).To(HaveLen(2))
		Expect(webRuns[0].RunID).To(Equal(r2))
		Expect(webRuns[1].RunID).To(Equal(r1))
		dbRuns, err := d.HostRuns(ctx, "db1", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(dbRuns).To(HaveLen(2))
		Expect(dbRuns[0].RunID).To(Equal(r3))
		Expect(dbRuns[1].RunID).To(Equal(r1))

		tasks, err := d.RunTasks(ctx, r1)
		Expect(err).ToNot(HaveOccurred())
		Expect(tasks).To(HaveLen(2))
		changes, err := d.HostChanges(ctx, "db1", 10)
		Expect(err).ToNot(HaveOccurred())
		foundMigrate := false
		for _, c := range changes {
			if c.Task == "migrate schema" && c.Status == "failed" {
				foundMigrate = true
			}
		}
		Expect(foundMigrate).To(BeTrue())

		// Retention: keep the two newest runs, then drop stale hosts.
		pruned, err := d.PruneRuns(ctx, "home", RetentionPolicy{MaxCount: 2})
		Expect(err).ToNot(HaveOccurred())
		Expect(pruned.Runs).To(Equal(int64(1)))
		runs, err = d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		webRuns, err = d.HostRuns(ctx, "web1", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(webRuns).To(HaveLen(1))
		Expect(webRuns[0].RunID).To(Equal(r2))
		// Every host was last seen days ago, so all three context rows are past
		// the hour-long delay and are removed.
		removed, err := d.PruneHosts(ctx, "home", time.Hour)
		Expect(err).ToNot(HaveOccurred())
		Expect(removed).To(Equal(int64(3)))
		hosts, err = d.ListHosts(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(hosts).To(BeEmpty())
	})
})

// SaveRun retry is idempotent: a failed playbook is recorded before its job
// returns an error, so River re-runs the job with the same run ID. Finalizing
// that run again must replace the first attempt's per-run rows instead of
// inserting duplicate primary keys.
var _ = Describe("DeleteRun", func() {
	It("removes a run with its child rows and rejects unknown IDs", func() {
		path := filepath.Join(GinkgoT().TempDir(), "strangsible.db")
		d, err := Open(context.Background(), path)
		Expect(err).ToNot(HaveOccurred(), "Open(%q)", path)
		defer d.Close()

		ctx := context.Background()
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{
			{Name: "home", Playbooks: []cfg.PlaybookConfig{{Name: "site.yml"}}},
		})).To(Succeed())
		rec := RunRecord{Project: "home", Playbook: "site.yml", State: RunStateQueued}
		Expect(d.CreateRun(ctx, &rec)).ToNot(HaveOccurred())
		Expect(d.SaveRun(ctx, RunInput{
			Run:   rec,
			Hosts: []HostRunRecord{{Project: "home", Host: "web1", Status: "ok", Ok: 1}},
			Tasks: []TaskStateRecord{{Project: "home", Host: "web1", Task: "install nginx", Status: "changed"}},
		})).ToNot(HaveOccurred())

		Expect(d.DeleteRun(ctx, rec.ID)).To(Succeed())
		_, err = d.Run(ctx, rec.ID)
		Expect(errors.Is(err, ErrNotFound)).To(BeTrue(), "the run should be gone")
		var hostRuns int64
		Expect(d.gdb.WithContext(ctx).Model(&HostRun{}).
			Where("run_id = ?", rec.ID).Count(&hostRuns).Error).To(Succeed())
		Expect(hostRuns).To(BeZero(), "per-host rows should go with the run")
		var taskRuns int64
		Expect(d.gdb.WithContext(ctx).Model(&TaskRun{}).
			Where("run_id = ?", rec.ID).Count(&taskRuns).Error).To(Succeed())
		Expect(taskRuns).To(BeZero(), "task runs should go with the run")
		runs, err := d.ListRuns(ctx, 10)
		Expect(err).ToNot(HaveOccurred())
		Expect(runs).To(BeEmpty())

		// Deleting an unknown (or already deleted) ID is reported, not
		// silently ignored.
		Expect(errors.Is(d.DeleteRun(ctx, rec.ID), ErrNotFound)).To(BeTrue())
	})
})

var _ = Describe("SaveRun retry", func() {
	It("replaces the first attempt's rows on a re-finalized run", func() {
		ctx := context.Background()
		d, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "strangsible.db"))
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()

		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{
			{Name: "home", Playbooks: []cfg.PlaybookConfig{{Name: "site.yml"}}},
		})).To(Succeed())
		run := RunRecord{
			Project: "home", Playbook: "site.yml", FinishedAt: time.Now().UTC(),
			ExitCode: 2, Success: false, Hosts: 2,
		}
		Expect(d.CreateRun(ctx, &run)).ToNot(HaveOccurred())
		in := RunInput{
			Run: run,
			Hosts: []HostRunRecord{
				{Host: "web1", Status: "ok", Ok: 1},
				{Host: "db1", Status: "failed", Failed: 1},
			},
			Tasks: []TaskStateRecord{
				{Host: "web1", Task: "install", Status: "ok"},
				{Host: "db1", Task: "configure", Status: "failed"},
			},
			Facts: map[string]json.RawMessage{"web1": json.RawMessage(`{"os":"linux"}`)},
		}
		Expect(d.SaveRun(ctx, in)).ToNot(HaveOccurred())

		// Same run ID, second attempt: only web1 answers and the task now changes.
		in.Hosts = []HostRunRecord{{Host: "web1", Status: "changed", Changed: 1}}
		in.Tasks = []TaskStateRecord{{Host: "web1", Task: "install", Status: "changed"}}
		in.Facts = nil
		Expect(d.SaveRun(ctx, in)).ToNot(HaveOccurred(), "SaveRun retry")

		count := func(model any) int64 {
			var n int64
			Expect(d.gdb.Model(model).Where("run_id = ?", run.ID).Count(&n).Error).ToNot(HaveOccurred(), "count %T", model)
			return n
		}
		Expect(count(&HostRun{})).To(Equal(int64(1)))
		Expect(count(&TaskRun{})).To(Equal(int64(1)))
		history, err := d.HostRuns(ctx, "web1", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(history).To(HaveLen(1))
		Expect(history[0].Status).To(Equal("changed"))
	})
})

var _ = Describe("sleepFor", func() {
	It("succeeds on a zero-length pause with a live context", func() {
		Expect(sleepFor(context.Background(), 0)).To(BeTrue())
	})

	It("is interrupted by a canceled context", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(sleepFor(ctx, time.Hour)).To(BeFalse())
	})
})

var _ = Describe("recordSchemaVersion", func() {
	var gdb *gorm.DB
	var origVersion string

	BeforeEach(func() {
		var err error
		gdb, err = gorm.Open(sqlite.Open(filepath.Join(GinkgoT().TempDir(), "versions.db")), &gorm.Config{})
		Expect(err).NotTo(HaveOccurred())
		Expect(gdb.AutoMigrate(&VersionRecord{})).To(Succeed())
		origVersion = version.Version
	})

	AfterEach(func() {
		// Restore the statically declared version so other specs see it.
		version.Version = origVersion
	})

	It("records a versioned build once", func() {
		version.Version = "9.9.9"
		lg := zap.NewNop().Sugar()
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		// Recording the same version again (a restart, or the worker's second
		// store handle) must not fail or duplicate the row.
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].Version).To(Equal("9.9.9"))
		Expect(rows[0].AppliedAt.IsZero()).To(BeFalse())
	})

	It("records each distinct version", func() {
		lg := zap.NewNop().Sugar()
		version.Version = "1.0.0"
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		version.Version = "2.0.0"
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(HaveLen(2))
	})

	It("skips an empty version", func() {
		lg := zap.NewNop().Sugar()
		version.Version = ""
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(BeEmpty())
	})
})

var _ = Describe("OAuthStateStore", func() {
	It("saves and atomically consumes states once, rejecting expired or unknown states", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "oauth.db"))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = db.Close() }()

		states := db.OAuthStates()
		Expect(states.Save(ctx, "live-state", time.Now().Add(time.Minute))).To(Succeed())
		Expect(states.Save(ctx, "expired-state", time.Now().Add(-time.Minute))).To(Succeed())

		ok, err := states.Consume(ctx, "live-state")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeTrue())

		// Single-use: second consume fails.
		ok, err = states.Consume(ctx, "live-state")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())

		// Expired, unknown, and empty states fail.
		ok, err = states.Consume(ctx, "expired-state")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
		ok, err = states.Consume(ctx, "unknown")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
		ok, err = states.Consume(ctx, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("SSHBackoffStore", func() {
	It("tracks consecutive failures per pair, enforces the backoff window and clears on recovery", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "backoff.db"))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = db.Close() }()

		backoffs := db.SSHBackoffs()
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		delayFn := func(n int) time.Duration { return time.Duration(n) * time.Minute }

		allowed, err := backoffs.Allowed(ctx, "demo", "site", base)
		Expect(err).NotTo(HaveOccurred())
		Expect(allowed).To(BeTrue())

		count, delay, err := backoffs.RecordFailure(ctx, "demo", "site", base, delayFn)
		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(1))
		Expect(delay).To(Equal(time.Minute))

		// Blocked before expiry, allowed for another pair, allowed once window elapses.
		allowed, err = backoffs.Allowed(ctx, "demo", "site", base.Add(30*time.Second))
		Expect(err).NotTo(HaveOccurred())
		Expect(allowed).To(BeFalse())
		allowed, err = backoffs.Allowed(ctx, "other", "site", base.Add(30*time.Second))
		Expect(err).NotTo(HaveOccurred())
		Expect(allowed).To(BeTrue())
		allowed, err = backoffs.Allowed(ctx, "demo", "site", base.Add(time.Minute))
		Expect(err).NotTo(HaveOccurred())
		Expect(allowed).To(BeTrue())

		// Second consecutive failure increments count.
		count, delay, err = backoffs.RecordFailure(ctx, "demo", "site", base.Add(time.Minute), delayFn)
		Expect(err).NotTo(HaveOccurred())
		Expect(count).To(Equal(2))
		Expect(delay).To(Equal(2 * time.Minute))

		cleared, err := backoffs.Clear(ctx, "demo", "site")
		Expect(err).NotTo(HaveOccurred())
		Expect(cleared).To(BeTrue())
		cleared, err = backoffs.Clear(ctx, "demo", "site")
		Expect(err).NotTo(HaveOccurred())
		Expect(cleared).To(BeFalse())

		allowed, err = backoffs.Allowed(ctx, "demo", "site", base.Add(90*time.Second))
		Expect(err).NotTo(HaveOccurred())
		Expect(allowed).To(BeTrue())
	})
})

var _ = Describe("RecordTaskRun and incremental streaming", func() {
	It("records tasks incrementally, notifies subscribers, and preserves IDs and timestamps on SaveRun", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "stream.db"))
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = db.Close() }()

		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{
			{Name: "home", Playbooks: []cfg.PlaybookConfig{{Name: "site"}}},
		})).To(Succeed())

		run := RunRecord{Project: "home", Playbook: "site", State: RunStateRunning}
		Expect(db.CreateRun(ctx, &run)).To(Succeed())

		ch, unsub := db.SubscribeRun(run.ID)
		defer unsub()

		Expect(db.UpdateRunCurrentTask(ctx, run.ID, "Install nginx")).To(Succeed())
		Eventually(ch, time.Second).Should(Receive())
		cur, err := db.Run(ctx, run.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(cur.CurrentTask).To(Equal("Install nginx"))

		t1 := time.Date(2026, 7, 1, 10, 0, 1, 0, time.UTC)
		t2 := time.Date(2026, 7, 1, 10, 0, 3, 0, time.UTC)

		rec1, err := db.RecordTaskRun(ctx, run.ID, "home", "site", TaskRunRecord{
			Host: "web1", Task: "Install nginx", Status: "changed", Diff: "+nginx", FinishedAt: t1,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(rec1.ID).NotTo(BeZero())
		Eventually(ch, time.Second).Should(Receive())

		rec2, err := db.RecordTaskRun(ctx, run.ID, "home", "site", TaskRunRecord{
			Host: "web2", Task: "Start nginx", Status: "ok", FinishedAt: t2,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(rec2.ID).To(BeNumerically(">", rec1.ID))
		Eventually(ch, time.Second).Should(Receive())

		afterFirst, err := db.RunTasksAfter(ctx, run.ID, rec1.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(afterFirst).To(HaveLen(1))
		Expect(afterFirst[0].ID).To(Equal(rec2.ID))

		hasWeb1, err := db.HasHostTaskRuns(ctx, run.ID, "home", "site", "web1")
		Expect(err).NotTo(HaveOccurred())
		Expect(hasWeb1).To(BeTrue())
		hasWeb3, err := db.HasHostTaskRuns(ctx, run.ID, "home", "site", "web3")
		Expect(err).NotTo(HaveOccurred())
		Expect(hasWeb3).To(BeFalse())

		// Finalize with TasksRecorded=true: existing task rows keep their IDs and timestamps.
		Expect(db.SaveRun(ctx, RunInput{
			Run: RunRecord{
				ID: run.ID, Project: "home", Playbook: "site",
				StartedAt: run.StartedAt, FinishedAt: t2.Add(time.Second),
				Success: true, Hosts: 2, ChangedHosts: 1, State: RunStateCompleted,
			},
			Hosts: []HostRunRecord{
				{Host: "web1", Status: "changed", TaskCounters: TaskCounters{Changed: 1}},
				{Host: "web2", Status: "ok", TaskCounters: TaskCounters{Ok: 1}},
			},
			TasksRecorded: true,
		})).To(Succeed())
		Eventually(ch, time.Second).Should(Receive())

		finalRun, err := db.Run(ctx, run.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(finalRun.CurrentTask).To(BeEmpty())

		all, err := db.RunTasks(ctx, run.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(HaveLen(2))
		Expect(all[0].ID).To(Equal(rec1.ID))
		Expect(all[0].FinishedAt).To(BeTemporally("==", t1))
		Expect(all[1].ID).To(Equal(rec2.ID))
		Expect(all[1].FinishedAt).To(BeTemporally("==", t2))

		// ClearRunResults removes prior tasks/host_runs cleanly before a retry.
		Expect(db.ClearRunResults(ctx, run.ID)).To(Succeed())
		cleared, err := db.RunTasks(ctx, run.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(cleared).To(BeEmpty())
	})

	It("protects config-managed SSH keys and secrets from edit/delete", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "from_config.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })

		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "cfgproj",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", Inventory: "inv.ini"},
			},
			SSHKeys: []cfg.SSHKeySpec{
				{Name: "cfg-key", PrivateKey: "dummy-pem"},
			},
		}})).To(Succeed())

		pid, err := db.ProjectID(ctx, "cfgproj")
		Expect(err).NotTo(HaveOccurred())

		keys, err := db.ListSSHKeys(ctx, pid)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(keys[0].FromConfig).To(BeTrue())

		Expect(db.DeleteSSHKey(ctx, pid, "cfg-key")).To(MatchError(ErrManagedByConfig))

		// API-added key can be deleted normally.
		Expect(db.AddSSHKey(ctx, SSHKeyRecord{
			ProjectID: pid, Name: "api-key", PrivateKey: "dummy-pem-2",
		})).To(Succeed())
		Expect(db.DeleteSSHKey(ctx, pid, "api-key")).To(Succeed())

		// Config-managed secret cannot be updated or deleted.
		Expect(db.AddSecret(ctx, SecretRecord{
			ProjectID: pid, Name: "cfg-secret", Values: []string{"v1"}, FromConfig: true,
		})).To(Succeed())
		_, err = db.UpdateSecret(ctx, pid, "cfg-secret", nil, []string{"v2"})
		Expect(err).To(MatchError(ErrManagedByConfig))
		Expect(db.DeleteSecret(ctx, pid, "cfg-secret")).To(MatchError(ErrManagedByConfig))
	})

	It("queries TaskChanges with host and task name filters", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "changes.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })

		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name:      "home",
			Playbooks: []cfg.PlaybookConfig{{Name: "site", Inventory: "inv.ini"}},
		}})).To(Succeed())

		run := &RunRecord{
			Project: "home", Playbook: "site", State: RunStateRunning,
		}
		Expect(db.CreateRun(ctx, run)).To(Succeed())

		t1 := time.Now().UTC().Truncate(time.Second)
		_, err = db.RecordTaskRun(ctx, run.ID, "home", "site", TaskRunRecord{
			Host: "web1", Task: "Install Nginx", Status: "changed", Diff: "+nginx", FinishedAt: t1,
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = db.RecordTaskRun(ctx, run.ID, "home", "site", TaskRunRecord{
			Host: "web2", Task: "Configure Firewall", Status: "changed", Diff: "+ufw", FinishedAt: t1.Add(time.Second),
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = db.RecordTaskRun(ctx, run.ID, "home", "site", TaskRunRecord{
			Host: "web1", Task: "Check status", Status: "ok", FinishedAt: t1.Add(2 * time.Second),
		})
		Expect(err).NotTo(HaveOccurred())

		all, err := db.TaskChanges(ctx, "home", "site", "", "", 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(all).To(HaveLen(2))
		Expect(all[0].Task).To(Equal("Configure Firewall"))
		Expect(all[1].Task).To(Equal("Install Nginx"))

		byHost, err := db.TaskChanges(ctx, "home", "site", "web1", "", 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(byHost).To(HaveLen(1))
		Expect(byHost[0].Host).To(Equal("web1"))

		byTask, err := db.TaskChanges(ctx, "home", "site", "", "nginx", 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(byTask).To(HaveLen(1))
		Expect(byTask[0].Task).To(Equal("Install Nginx"))
	})

	It("records and lists webhook events newest first", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "webhooks.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })

		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "gitproj"}})).To(Succeed())
		pid, err := db.ProjectID(ctx, "gitproj")
		Expect(err).NotTo(HaveOccurred())

		t1 := time.Now().UTC().Truncate(time.Second)
		Expect(db.RecordWebhookEvent(ctx, WebhookEventRecord{
			ProjectID: pid, Branch: "main", Rev: "abc123", Changed: true, Status: "ok", CreatedAt: t1,
		})).To(Succeed())
		Expect(db.RecordWebhookEvent(ctx, WebhookEventRecord{
			ProjectID: pid, Branch: "dev", Status: "error", Error: "fetch failed", CreatedAt: t1.Add(time.Second),
		})).To(Succeed())

		events, err := db.ListWebhookEvents(ctx, pid, 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(events).To(HaveLen(2))
		Expect(events[0].Status).To(Equal("error"))
		Expect(events[0].Error).To(Equal("fetch failed"))
		Expect(events[1].Status).To(Equal("ok"))
		Expect(events[1].Rev).To(Equal("abc123"))
	})

	It("creates, lists, verifies, and deletes project-scoped webhook keys", func() {
		ctx := context.Background()
		db, err := Open(ctx, filepath.Join(GinkgoT().TempDir(), "webhook-keys.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })

		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "p1"}, {Name: "p2"}})).To(Succeed())
		p1, err := db.ProjectID(ctx, "p1")
		Expect(err).NotTo(HaveOccurred())
		p2, err := db.ProjectID(ctx, "p2")
		Expect(err).NotTo(HaveOccurred())

		raw, key, err := db.CreateWebhookKey(ctx, p1, "github")
		Expect(err).NotTo(HaveOccurred())
		Expect(raw).To(HavePrefix("whk_"))
		Expect(key.Name).To(Equal("github"))
		Expect(key.Prefix).To(HavePrefix("whk_"))

		// Duplicate name on same project fails with ErrWebhookKeyExists.
		_, _, err = db.CreateWebhookKey(ctx, p1, "github")
		Expect(err).To(MatchError(ErrWebhookKeyExists))

		// Same name on a different project is allowed.
		_, _, err = db.CreateWebhookKey(ctx, p2, "github")
		Expect(err).NotTo(HaveOccurred())

		// Lookup succeeds on p1 and updates LastUsedAt, fails on p2.
		found, err := db.LookupWebhookKey(ctx, p1, raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(found.Name).To(Equal("github"))
		Expect(found.LastUsedAt).NotTo(BeNil())

		_, err = db.LookupWebhookKey(ctx, p2, raw)
		Expect(err).To(MatchError(ErrNotFound))

		keys, err := db.ListWebhookKeys(ctx, p1)
		Expect(err).NotTo(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(keys[0].Name).To(Equal("github"))

		Expect(db.DeleteWebhookKey(ctx, p1, "github")).To(Succeed())
		Expect(db.DeleteWebhookKey(ctx, p1, "github")).To(MatchError(ErrNotFound))
		_, err = db.LookupWebhookKey(ctx, p1, raw)
		Expect(err).To(MatchError(ErrNotFound))
	})
})
