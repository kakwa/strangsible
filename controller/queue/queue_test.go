package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/utils/sqlitedsn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestJobQueue(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JobQueue Suite")
}

// --- schedule jitter -------------------------------------------------------

var _ = Describe("schedule jitter", func() {
	It("leaves the schedule untouched when jitter is disabled", func() {
		inner, err := cron.ParseStandard("@every 1h")
		Expect(err).NotTo(HaveOccurred())
		Expect(withJitter(inner, "one/pb", 0)).To(Equal(inner))
		Expect(withJitter(inner, "one/pb", -time.Minute)).To(Equal(inner))
	})

	It("gives each job a stable offset inside the window", func() {
		inner, err := cron.ParseStandard("0 3 * * *") // daily at 03:00 local
		Expect(err).NotTo(HaveOccurred())
		const jitter = 10 * time.Minute

		// Anchor the base an hour after an occurrence so no occurrence can
		// fall inside the offset window regardless of the time zone.
		base := inner.Next(time.Now()).Add(time.Hour)
		plain := inner.Next(base)

		offsetOf := func(key string) time.Duration {
			return withJitter(inner, key, jitter).Next(base).Sub(plain)
		}
		Expect(offsetOf("one/pb")).To(Equal(offsetOf("one/pb")), "the offset is stable per job")

		seen := map[time.Duration]bool{}
		for _, key := range []string{"a/pb", "b/pb", "c/pb", "d/pb", "e/pb", "f/pb", "g/pb", "h/pb"} {
			offset := offsetOf(key)
			Expect(offset).To(BeNumerically(">=", 0))
			Expect(offset).To(BeNumerically("<", jitter))
			seen[offset] = true
		}
		Expect(len(seen)).To(BeNumerically(">=", 2), "jobs sharing a schedule spread across the window")
	})

	It("shifts every occurrence of an absolute schedule by the same offset", func() {
		inner, err := cron.ParseStandard("0 3 * * *")
		Expect(err).NotTo(HaveOccurred())
		const jitter = 5 * time.Minute
		wrapped := withJitter(inner, "one/pb", jitter)

		// The offset of the first occurrence, measured against the plain
		// schedule queried at the same instant.
		base := inner.Next(time.Now()).Add(time.Hour)
		prev := wrapped.Next(base)
		offset := prev.Sub(inner.Next(base))
		Expect(offset).To(BeNumerically(">=", 0))
		Expect(offset).To(BeNumerically("<", jitter))

		// Each following occurrence is the plain schedule's next occurrence
		// plus the same offset: the period is preserved and no run is
		// skipped or repeated.
		for i := 0; i < 5; i++ {
			next := wrapped.Next(prev)
			Expect(next.Sub(inner.Next(prev))).To(Equal(offset), "occurrence %d keeps the offset", i)
			prev = next
		}
	})

	It("spreads @every jobs by shifting their first run only", func() {
		inner, err := cron.ParseStandard("@every 1h")
		Expect(err).NotTo(HaveOccurred())
		const jitter = 10 * time.Minute
		wrapped := withJitter(inner, "one/pb", jitter)

		start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		first := wrapped.Next(start)
		Expect(first.Sub(start.Add(time.Hour))).To(BeNumerically(">=", 0))
		Expect(first.Sub(start.Add(time.Hour))).To(BeNumerically("<", jitter))

		// The period is untouched afterwards: no drift, no accumulation.
		// ConstantDelaySchedule rounds each occurrence down to a whole
		// second, so the run after the shifted first one lands within a
		// second of the plain period; once aligned the gap is exact.
		second := wrapped.Next(first)
		Expect(second.Sub(first)).To(BeNumerically(">", time.Hour-time.Second))
		Expect(second.Sub(first)).To(BeNumerically("<=", time.Hour))
		third := wrapped.Next(second)
		Expect(third.Sub(second)).To(Equal(time.Hour))
		fourth := wrapped.Next(third)
		Expect(fourth.Sub(third)).To(Equal(time.Hour))
	})

	It("caps the window to a fraction of the schedule period", func() {
		inner, err := cron.ParseStandard("@every 1m")
		Expect(err).NotTo(HaveOccurred())
		Expect(schedulePeriod(inner)).To(Equal(time.Minute))

		// A one hour window on a one minute schedule is capped to
		// period/jitterMaxFraction, so the first run cannot shift by more
		// than the cap even though the raw hash offset would be larger.
		start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		first := withJitter(inner, "one/pb", time.Hour).Next(start)
		Expect(first.Sub(start.Add(time.Minute))).To(BeNumerically("<", time.Minute/jitterMaxFraction))
	})
})

// --- scheduler and reconcile -----------------------------------------------

type callCounter struct {
	mu    sync.Mutex
	calls map[string]int
}

func newCallCounter() *callCounter { return &callCounter{calls: map[string]int{}} }

func (c *callCounter) run(_ context.Context, project, playbook string) error {
	c.mu.Lock()
	c.calls[project+"/"+playbook]++
	c.mu.Unlock()
	return nil
}

func (c *callCounter) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[key]
}

func waitFor(t GinkgoTInterface, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func startScheduler(t GinkgoTInterface, s *Scheduler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("scheduler did not stop after cancellation")
		}
	})
}

func newTestSQLiteClient(t GinkgoTInterface, run func(ctx context.Context, project, pb string, runID uuid.UUID, check bool) error, opts ...OpenOption) *Client {
	t.Helper()
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "river.db")
	allOpts := append([]OpenOption{withTestOnly()}, opts...)
	client, err := Open(context.Background(), dsn, 2, run, zap.NewNop(), allOpts...)
	Expect(err).NotTo(HaveOccurred(), "open sqlite queue")
	ctx := context.Background()
	Expect(client.Start(ctx)).NotTo(HaveOccurred(), "start sqlite queue")
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Stop(stopCtx)
		client.Close()
	})
	return client
}

var _ = Describe("Scheduler.reconcile", func() {
	It("ignores duplicate jobs", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b := &stubBackend{}
		c := newClient(b, nil, zap.NewNop().Sugar())
		job := Job{Project: "dup", Playbook: "pb", Schedule: "@every 1h"}
		s := New(c, "", func() []Job { return []Job{job, job} }, zap.NewNop())

		s.reconcile(ctx)
		s.mu.Lock()
		entries := len(s.entries)
		s.mu.Unlock()
		Expect(entries).To(Equal(1), "duplicate job should be ignored")
		Expect(b.activePeriodic()).To(Equal(1))
		s.stopAll()
		Expect(b.activePeriodic()).To(Equal(0))
	})

	It("skips a job with an invalid schedule", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b := &stubBackend{}
		c := newClient(b, nil, zap.NewNop().Sugar())
		s := New(c, "", func() []Job {
			return []Job{{Project: "bad", Playbook: "pb", Schedule: "not-a-schedule"}}
		}, zap.NewNop())

		s.reconcile(ctx)
		s.mu.Lock()
		entries := len(s.entries)
		s.mu.Unlock()
		Expect(entries).To(Equal(0), "invalid schedule should be skipped")
		Expect(b.activePeriodic()).To(Equal(0))
	})

	It("skips enqueueing in the periodic constructor while SSH backoff is active", func() {
		c := newClient(&stubBackend{}, nil, zap.NewNop().Sugar())
		s := New(c, "", nil, zap.NewNop())
		ctor := s.constructor(Job{Project: "demo", Playbook: "pb", Schedule: "@every 1m"})

		args, opts := ctor()
		Expect(args).To(Equal(PlaybookRunArgs{Project: "demo", Playbook: "pb"}))
		Expect(opts).NotTo(BeNil())
		Expect(opts.UniqueOpts).To(Equal(inFlightUniqueOpts))

		c.recordSSHFailure(context.Background(), "demo", "pb")
		args, opts = ctor()
		Expect(args).To(BeNil())
		Expect(opts).To(BeNil())
	})

	It("restarts a job when its schedule changes", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		counter := newCallCounter()
		client := newTestSQLiteClient(GinkgoT(), func(ctx context.Context, project, pb string, _ uuid.UUID, _ bool) error {
			return counter.run(ctx, project, pb)
		})
		var mu sync.Mutex
		schedule := "@every 1h"
		s := New(client, "", func() []Job {
			mu.Lock()
			defer mu.Unlock()
			return []Job{{Project: "changing", Playbook: "pb", Schedule: schedule}}
		}, zap.NewNop())
		defer s.stopAll()

		setSchedule := func(next string) {
			mu.Lock()
			schedule = next
			mu.Unlock()
			s.reconcile(ctx)
		}
		spec := func() string {
			s.mu.Lock()
			defer s.mu.Unlock()
			if e, ok := s.entries[runKey("changing", "pb")]; ok {
				return e.spec
			}
			return ""
		}

		s.reconcile(ctx)
		Expect(spec()).To(Equal("@every 1h"), "initial schedule")
		setSchedule("@every 1s")
		Expect(spec()).To(Equal("@every 1s"), "schedule after change")
		waitFor(GinkgoT(), "the rescheduled job to run", func() bool { return counter.count("changing/pb") >= 1 })

		// With no fallback either, an empty schedule is manual-only.
		setSchedule("")
		Expect(spec()).To(BeEmpty(), "schedule after clearing")
	})

	It("restarts a job when its jitter changes", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		counter := newCallCounter()
		client := newTestSQLiteClient(GinkgoT(), func(ctx context.Context, project, pb string, _ uuid.UUID, _ bool) error {
			return counter.run(ctx, project, pb)
		})
		var mu sync.Mutex
		jitter := 5 * time.Minute
		s := New(client, "", func() []Job {
			mu.Lock()
			defer mu.Unlock()
			return []Job{{Project: "jittering", Playbook: "pb", Schedule: "@every 1s", Jitter: jitter}}
		}, zap.NewNop())
		defer s.stopAll()

		setJitter := func(next time.Duration) {
			mu.Lock()
			jitter = next
			mu.Unlock()
			s.reconcile(ctx)
		}
		entryJitter := func() (time.Duration, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			e, ok := s.entries[runKey("jittering", "pb")]
			if !ok {
				return 0, false
			}
			return e.jitter, true
		}

		s.reconcile(ctx)
		got, ok := entryJitter()
		Expect(ok).To(BeTrue(), "the job is scheduled")
		Expect(got).To(Equal(5*time.Minute), "initial jitter")
		setJitter(0)
		got, ok = entryJitter()
		Expect(ok).To(BeTrue(), "the job is still scheduled")
		Expect(got).To(Equal(time.Duration(0)), "a jitter change restarts the entry")
		waitFor(GinkgoT(), "the re-jittered job to run", func() bool { return counter.count("jittering/pb") >= 1 })
	})
})

var _ = Describe("Scheduler", func() {
	It("runs each explicit schedule independently", func() {
		counter := newCallCounter()
		client := newTestSQLiteClient(GinkgoT(), func(ctx context.Context, project, pb string, _ uuid.UUID, _ bool) error {
			return counter.run(ctx, project, pb)
		})
		s := New(client, "@every 1h", func() []Job {
			return []Job{
				{Project: "fast", Playbook: "pb", Schedule: "@every 1s"},
				{Project: "slow", Playbook: "pb", Schedule: "@every 1h"},
				{Project: "fallback", Playbook: "pb"}, // inherits the 1h fallback
			}
		}, zap.NewNop())
		// Tests can inspect the unexported reconcile interval because they live
		// in the same package; production uses the 10-second default.
		s.reconcileInterval = 10 * time.Millisecond
		startScheduler(GinkgoT(), s)

		waitFor(GinkgoT(), "the fast job to run 3 times", func() bool { return counter.count("fast/pb") >= 3 })
		Expect(counter.count("slow/pb")).To(Equal(0), "slow job should not run before its first tick")
		Expect(counter.count("fallback/pb")).To(Equal(0), "fallback job should not run before its first tick")
	})

	It("uses the fallback schedule for jobs without one", func() {
		counter := newCallCounter()
		client := newTestSQLiteClient(GinkgoT(), func(ctx context.Context, project, pb string, _ uuid.UUID, _ bool) error {
			return counter.run(ctx, project, pb)
		})
		s := New(client, "@every 1s", func() []Job {
			return []Job{{Project: "inherits", Playbook: "pb"}} // no explicit schedule
		}, zap.NewNop())
		s.reconcileInterval = 10 * time.Millisecond
		startScheduler(GinkgoT(), s)

		waitFor(GinkgoT(), "the fallback job to run twice", func() bool { return counter.count("inherits/pb") >= 2 })
	})

	It("reconciles the live job list", func() {
		counter := newCallCounter()
		client := newTestSQLiteClient(GinkgoT(), func(ctx context.Context, project, pb string, _ uuid.UUID, _ bool) error {
			return counter.run(ctx, project, pb)
		})
		var mu sync.Mutex
		jobs := []Job{{Project: "old", Playbook: "pb", Schedule: "@every 1s"}}
		provider := func() []Job {
			mu.Lock()
			defer mu.Unlock()
			return append([]Job(nil), jobs...)
		}
		setJobs := func(next ...Job) {
			mu.Lock()
			jobs = next
			mu.Unlock()
		}

		s := New(client, "", provider, zap.NewNop())
		s.reconcileInterval = 10 * time.Millisecond
		startScheduler(GinkgoT(), s)
		waitFor(GinkgoT(), "the old job to run", func() bool { return counter.count("old/pb") >= 1 })

		setJobs(Job{Project: "new", Playbook: "pb", Schedule: "@every 1s"})
		waitFor(GinkgoT(), "the new job to run", func() bool { return counter.count("new/pb") >= 1 })
		oldAtSwitch := counter.count("old/pb")
		time.Sleep(2 * time.Second)
		Expect(counter.count("old/pb")).To(Equal(oldAtSwitch), "removed job must not run after being reconciled out")
	})
})

// --- SQLite queue ----------------------------------------------------------

var _ = Describe("Open", func() {
	It("opens an sqlite queue that works an enqueued run", func() {
		GinkgoT().Parallel()

		dsn := "sqlite://" + filepath.Join(GinkgoT().TempDir(), "river.db")
		type worked struct {
			project, playbook string
			runID             uuid.UUID
			check             bool
		}
		got := make(chan worked, 1)
		client, err := Open(context.Background(), dsn, 1, func(_ context.Context, project, playbook string, runID uuid.UUID, check bool) error {
			got <- worked{project, playbook, runID, check}
			return nil
		}, zap.NewNop())
		Expect(err).NotTo(HaveOccurred(), "open sqlite queue")
		defer client.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		Expect(client.Start(ctx)).NotTo(HaveOccurred(), "start")
		runID := uuid.MustParse("01940000-0000-7000-8000-000000000042")
		jobID, err := client.EnqueueRun(ctx, "demo", "demo", runID, false)
		Expect(err).NotTo(HaveOccurred(), "enqueue")
		Expect(jobID).NotTo(BeEmpty())

		// Receive() drains the channel, so assert on the payload inside the
		// matcher instead of reading the channel a second time.
		Eventually(got, "15s", "100ms").Should(
			Receive(Equal(worked{"demo", "demo", runID, false})),
			"job should be worked with the expected payload")

		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		Expect(client.Stop(stopCtx)).NotTo(HaveOccurred(), "stop")
	})
})

var _ = Describe("EnqueueRun in-flight guard", func() {
	It("rejects a second run of a pair until the first run finishes", func() {
		GinkgoT().Parallel()

		started := make(chan struct{}, 8)
		release := make(chan struct{})
		dsn := "sqlite://" + filepath.Join(GinkgoT().TempDir(), "river.db")
		client, err := Open(context.Background(), dsn, 1, func(ctx context.Context, _, _ string, _ uuid.UUID, _ bool) error {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		}, zap.NewNop())
		Expect(err).NotTo(HaveOccurred(), "open sqlite queue")
		defer client.Close()

		ctx := context.Background()
		Expect(client.Start(ctx)).NotTo(HaveOccurred(), "start")

		jobID, err := client.EnqueueRun(ctx, "demo", "site", uuid.MustParse("01940000-0000-7000-8000-000000000001"), false)
		Expect(err).NotTo(HaveOccurred(), "first enqueue")
		Expect(jobID).NotTo(BeEmpty())
		Eventually(started, "15s", "50ms").Should(Receive(), "the run should start")

		// The pair is marked in flight: a second run of it is rejected while
		// the first is still working.
		_, err = client.EnqueueRun(ctx, "demo", "site", uuid.MustParse("01940000-0000-7000-8000-000000000002"), false)
		Expect(err).To(MatchError(ErrRunInFlight), "concurrent run of the pair")

		// A different pair is unaffected.
		otherID, err := client.EnqueueRun(ctx, "demo", "other", uuid.MustParse("01940000-0000-7000-8000-000000000003"), false)
		Expect(err).NotTo(HaveOccurred(), "different pair should enqueue")
		Expect(otherID).NotTo(BeEmpty())

		// Once the run finishes its mark is released and the pair is free.
		close(release)
		Eventually(func() error {
			_, err := client.EnqueueRun(ctx, "demo", "site", uuid.MustParse("01940000-0000-7000-8000-000000000004"), false)
			return err
		}, "15s", "100ms").Should(Succeed(), "the pair should be free after the run finishes")
	})

	It("enforces uniqueness and releases the pair across two clients sharing one database", func() {
		GinkgoT().Parallel()

		dsn := "sqlite://" + filepath.Join(GinkgoT().TempDir(), "shared.db")
		ctx := context.Background()

		// Client A enqueues jobs (never starts workers); Client B works them.
		clientA, err := Open(ctx, dsn, 1, nil, zap.NewNop())
		Expect(err).NotTo(HaveOccurred(), "open client A")
		defer clientA.Close()

		started := make(chan struct{}, 8)
		release := make(chan struct{})
		clientB, err := Open(ctx, dsn, 1, func(ctx context.Context, _, _ string, _ uuid.UUID, _ bool) error {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		}, zap.NewNop())
		Expect(err).NotTo(HaveOccurred(), "open client B")
		defer clientB.Close()
		Expect(clientB.Start(ctx)).To(Succeed())
		defer func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = clientB.Stop(stopCtx)
		}()

		_, err = clientA.EnqueueRun(ctx, "demo", "site", uuid.New(), false)
		Expect(err).NotTo(HaveOccurred(), "client A first enqueue")
		Eventually(started, "15s", "50ms").Should(Receive(), "client B should work the run")

		// While client B is working the job, both clients reject duplicates.
		_, err = clientA.EnqueueRun(ctx, "demo", "site", uuid.New(), false)
		Expect(err).To(MatchError(ErrRunInFlight), "client A must see in-flight run from DB")
		_, err = clientB.EnqueueRun(ctx, "demo", "site", uuid.New(), false)
		Expect(err).To(MatchError(ErrRunInFlight), "client B must see in-flight run from DB")

		// Once client B finishes, client A can enqueue the pair again without
		// ever having received a local completion callback.
		close(release)
		Eventually(func() error {
			_, err := clientA.EnqueueRun(ctx, "demo", "site", uuid.New(), false)
			return err
		}, "15s", "100ms").Should(Succeed(), "client A should be able to re-enqueue after client B finishes")
	})
})

var _ = Describe("Client.CancelStaleRuns", func() {
	It("cancels stale and retryable runs on the sqlite backend", func() {
		GinkgoT().Parallel()

		ctx := context.Background()
		dsn := "sqlite://" + filepath.Join(GinkgoT().TempDir(), "river.db")
		client, err := Open(ctx, dsn, 1, nil, zap.NewNop())
		Expect(err).NotTo(HaveOccurred(), "open sqlite queue")
		defer client.Close()

		// A second connection ages and inspects the jobs directly.
		db, err := sql.Open("sqlite", sqlitedsn.DSN(dsn))
		Expect(err).NotTo(HaveOccurred(), "open sqlite for aging")
		defer db.Close()

		old := time.Now().Add(-time.Hour).UTC()
		ids := make([]int64, 0, 2)
		for i := 0; i < 2; i++ {
			// Distinct pairs: the in-flight guard rejects a second run of a
			// pair whose first run never finished (nothing works these jobs).
			jobID, err := client.EnqueueRun(ctx, "stale", fmt.Sprintf("demo-%d", i), uuid.MustParse(fmt.Sprintf("01940000-0000-7000-8000-%012d", i+1)), false)
			Expect(err).NotTo(HaveOccurred(), "enqueue")
			id, err := strconv.ParseInt(jobID, 10, 64)
			Expect(err).NotTo(HaveOccurred(), "parse job ID")
			ids = append(ids, id)
		}

		for _, id := range ids {
			_, err := db.ExecContext(ctx,
				`UPDATE river_job SET created_at = ? WHERE id = ?`, old, id)
			Expect(err).NotTo(HaveOccurred(), "age job")
		}
		// A failure before the server went offline leaves a job retryable; that
		// retry is stale too and must not be worked on startup.
		_, err = db.ExecContext(ctx,
			`UPDATE river_job SET state = 'retryable' WHERE id = ?`, ids[1])
		Expect(err).NotTo(HaveOccurred(), "make job retryable")

		canceled, err := client.CancelStaleRuns(ctx, 10*time.Minute)
		Expect(err).NotTo(HaveOccurred(), "cancel stale runs")
		Expect(canceled).To(Equal(int64(2)))

		for _, id := range ids {
			var state string
			Expect(db.QueryRowContext(ctx, `SELECT state FROM river_job WHERE id = ?`, id).Scan(&state)).To(Succeed(), "read job state")
			Expect(state).To(Equal("cancelled"), "stale job %d should be cancelled", id)
		}
	})

	It("delegates to the backend with the given max age", func() {
		b := &stubBackend{}
		c := newClient(b, nil, zap.NewNop().Sugar())

		_, err := c.CancelStaleRuns(context.Background(), 3*time.Minute)
		Expect(err).NotTo(HaveOccurred(), "CancelStaleRuns")
		Expect(b.staleCall).To(Equal(1), "backend should get exactly one call")
		Expect(b.staleMax).To(Equal(3*time.Minute), "backend should see the given max age")
	})
})

// --- SSH backoff -----------------------------------------------------------

// jobRowFor builds a job row whose encoded args name the given pair, the way
// River hands job state to the error handler.
func jobRowFor(project, pb string) *rivertype.JobRow {
	args, err := json.Marshal(PlaybookRunArgs{Project: project, Playbook: pb, RunID: uuid.MustParse("01940000-0000-7000-8000-000000000042")})
	if err != nil {
		panic(err)
	}
	return &rivertype.JobRow{ID: 1, Attempt: 1, MaxAttempts: 3, EncodedArgs: args}
}

type stubBackend struct {
	mu         sync.Mutex
	enqueued   []string
	staleMax   time.Duration
	staleCall  int
	nextHandle rivertype.PeriodicJobHandle
	periodic   map[rivertype.PeriodicJobHandle]*river.PeriodicJob
}

func (b *stubBackend) EnqueueRun(_ context.Context, project, pb string, _ uuid.UUID, _ bool) (string, error) {
	b.enqueued = append(b.enqueued, project+"/"+pb)
	return "1", nil
}

func (b *stubBackend) CancelJob(_ context.Context, _ int64) error { return nil }

func (b *stubBackend) CancelStale(_ context.Context, maxAge time.Duration) (int64, error) {
	b.staleCall++
	b.staleMax = maxAge
	return 0, nil
}

func (b *stubBackend) AddPeriodicJob(job *river.PeriodicJob) (rivertype.PeriodicJobHandle, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.periodic == nil {
		b.periodic = make(map[rivertype.PeriodicJobHandle]*river.PeriodicJob)
	}
	b.nextHandle++
	b.periodic[b.nextHandle] = job
	return b.nextHandle, nil
}

func (b *stubBackend) RemovePeriodicJob(handle rivertype.PeriodicJobHandle) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.periodic, handle)
}

func (b *stubBackend) activePeriodic() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.periodic)
}

func (b *stubBackend) Start(context.Context) error { return nil }
func (b *stubBackend) Stop(context.Context) error  { return nil }
func (b *stubBackend) Close()                      {}

var _ = Describe("Client.ScheduledRunAllowed", func() {
	It("pauses a pair after an SSH failure and resumes after recovery", func() {
		ctx := context.Background()
		c := newClient(&stubBackend{}, nil, zap.NewNop().Sugar())

		Expect(c.ScheduledRunAllowed(ctx, "demo", "bootstrap")).To(BeTrue(), "fresh run should be allowed")
		c.recordSSHFailure(ctx, "demo", "bootstrap")
		Expect(c.ScheduledRunAllowed(ctx, "demo", "bootstrap")).To(BeFalse(), "scheduled run should be paused after an SSH failure")
		Expect(c.ScheduledRunAllowed(ctx, "other", "bootstrap")).To(BeTrue(), "backoff must be scoped to one project/playbook pair")

		c.clearSSHBackoff(ctx, "demo", "bootstrap")
		Expect(c.ScheduledRunAllowed(ctx, "demo", "bootstrap")).To(BeTrue(), "scheduled run should resume after SSH recovery")
	})

	It("shares backoff state across clients using a common BackoffStore", func() {
		ctx := context.Background()
		shared := newMemoryBackoffStore()
		serverA := newClient(&stubBackend{}, shared, zap.NewNop().Sugar())
		serverB := newClient(&stubBackend{}, shared, zap.NewNop().Sugar())

		serverB.recordSSHFailure(ctx, "demo", "bootstrap")
		Expect(serverA.ScheduledRunAllowed(ctx, "demo", "bootstrap")).To(BeFalse(), "server A must observe backoff recorded by server B")

		serverA.clearSSHBackoff(ctx, "demo", "bootstrap")
		Expect(serverB.ScheduledRunAllowed(ctx, "demo", "bootstrap")).To(BeTrue(), "server B must observe recovery cleared by server A")
	})
})

var _ = Describe("sshBackoffDuration", func() {
	tests := []struct {
		failures int
		want     time.Duration
	}{
		{0, 0},
		{1, time.Minute},
		{2, 2 * time.Minute},
		{3, 4 * time.Minute},
		{20, sshBackoffMax},
	}
	for _, tt := range tests {
		It(fmt.Sprintf("%d consecutive failures", tt.failures), func() {
			Expect(sshBackoffDuration(tt.failures)).To(Equal(tt.want))
		})
	}
})

var _ = Describe("sshConnectionErrorHandler", func() {
	It("cancels SSH failures and leaves ordinary errors and panics to River's retry policy", func() {
		h := &sshConnectionErrorHandler{}
		ctx := context.Background()

		res := h.HandleError(ctx, jobRowFor("demo", "bootstrap"), fmt.Errorf("run failed: %w", playbook.ErrSSHConnection))
		Expect(res).NotTo(BeNil(), "SSH failure must be canceled")
		Expect(res.SetCancelled).To(BeTrue())
		Expect(h.HandleError(ctx, jobRowFor("demo", "bootstrap"), errors.New("ordinary playbook failure"))).To(BeNil(), "ordinary failure should use River's retry policy")
		Expect(h.HandlePanic(ctx, jobRowFor("demo", "bootstrap"), "boom", "")).To(BeNil(), "panic should use River's retry policy")
	})
})

// Keep the handler interface assertion here so signature changes are caught.
var _ river.ErrorHandler = &sshConnectionErrorHandler{}

// --- zap slog handler ------------------------------------------------------

// captureCore records every entry written through it so tests can assert on
// levels, messages and fields.
type captureCore struct {
	zapcore.LevelEnabler
	mu      sync.Mutex
	entries []capturedEntry
}

type capturedEntry struct {
	level   zapcore.Level
	message string
	fields  []zap.Field
}

func newCaptureCore(level zapcore.Level) *captureCore {
	return &captureCore{LevelEnabler: zapcore.LevelEnabler(level)}
}

func (c *captureCore) With(_ []zap.Field) zapcore.Core { return c }

func (c *captureCore) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) {
		return ce.AddCore(e, c)
	}
	return ce
}

func (c *captureCore) Write(e zapcore.Entry, f []zap.Field) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = append(c.entries, capturedEntry{level: e.Level, message: e.Message, fields: append([]zap.Field{}, f...)})
	return nil
}

func (c *captureCore) Sync() error { return nil }

func (c *captureCore) all() []capturedEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedEntry{}, c.entries...)
}

func (c *captureCore) last() (capturedEntry, bool) {
	entries := c.all()
	if len(entries) == 0 {
		return capturedEntry{}, false
	}
	return entries[len(entries)-1], true
}

// assertFields checks that got contains each want field exactly once.
func assertFields(t GinkgoTInterface, got, want []zap.Field) {
	t.Helper()
	Expect(got).To(HaveLen(len(want)), "captured %d fields, want %d: %v", len(got), len(want), got)
	for _, wf := range want {
		found := false
		for _, f := range got {
			if f.Equals(wf) {
				found = true
				break
			}
		}
		Expect(found).To(BeTrue(), "missing field %s (%T)", wf.Key, wf)
	}
}

var _ = Describe("zapSlogHandler", func() {
	cases := []struct {
		slog slog.Level
		zap  zapcore.Level
	}{
		{slog.LevelDebug, zapcore.DebugLevel},
		{slog.LevelInfo, zapcore.InfoLevel},
		{slog.LevelWarn, zapcore.WarnLevel},
		{slog.LevelError, zapcore.ErrorLevel},
	}
	for _, tc := range cases {
		It(fmt.Sprintf("maps %v to %v", tc.slog, tc.zap), func() {
			core := newCaptureCore(zapcore.DebugLevel)
			logger := slog.New(newZapSlogHandler(core))
			logger.Log(context.Background(), tc.slog, "message "+tc.slog.String())

			entry, ok := core.last()
			Expect(ok).To(BeTrue(), "level %v: no entry captured", tc.slog)
			Expect(entry.level).To(Equal(tc.zap), "level %v: wrong zap level", tc.slog)
		})
	}

	It("drops levels below the enabled threshold", func() {
		core := newCaptureCore(zapcore.WarnLevel)
		logger := slog.New(newZapSlogHandler(core))

		logger.Debug("dropped")
		logger.Info("dropped too")
		Expect(core.all()).To(BeEmpty(), "debug/info should be dropped at the warn threshold")
		logger.Warn("kept")
		logger.Error("kept too")
		Expect(core.all()).To(HaveLen(2), "warn/error should be kept at the warn threshold")
	})

	It("captures every slog attribute kind as the matching zap field", func() {
		core := newCaptureCore(zapcore.DebugLevel)
		logger := slog.New(newZapSlogHandler(core))
		now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

		logger.Info("all kinds",
			"b", true,
			"d", 1500*time.Millisecond,
			"f", 1.5,
			"i", int64(42),
			"s", "hello",
			"t", now,
			"u", uint64(7),
			"a", "any-value",
		)

		entry, ok := core.last()
		Expect(ok).To(BeTrue(), "no entry captured")
		assertFields(GinkgoT(), entry.fields, []zap.Field{
			zap.Bool("b", true),
			zap.Duration("d", 1500*time.Millisecond),
			zap.Float64("f", 1.5),
			zap.Int64("i", 42),
			zap.String("s", "hello"),
			zap.Time("t", now),
			zap.Uint64("u", 7),
			zap.Any("a", "any-value"),
		})
	})

	It("flattens slog groups into dotted field names", func() {
		core := newCaptureCore(zapcore.DebugLevel)
		logger := slog.New(newZapSlogHandler(core))

		logger.Info("grouped",
			slog.Group("job",
				slog.String("kind", "playbook_run"),
				slog.Int("attempt", 2),
			),
		)

		entry, ok := core.last()
		Expect(ok).To(BeTrue(), "no entry captured")
		// slog.Int is a KindInt64, so the handler emits zap.Int64.
		assertFields(GinkgoT(), entry.fields, []zap.Field{
			zap.String("job.kind", "playbook_run"),
			zap.Int64("job.attempt", 2),
		})
	})

	It("applies WithGroup and WithAttrs before each record", func() {
		core := newCaptureCore(zapcore.DebugLevel)
		handler := slog.Handler(newZapSlogHandler(core))

		handler = handler.WithGroup("outer").WithAttrs([]slog.Attr{slog.String("static", "yes")})
		logger := slog.New(handler)
		logger.Info("nested",
			slog.Group("inner", slog.String("leaf", "value")),
		)

		entry, ok := core.last()
		Expect(ok).To(BeTrue(), "no entry captured")
		// slog.WithAttrs places the attributes in the handler's current group,
		// so "static" lands under "outer" as well.
		assertFields(GinkgoT(), entry.fields, []zap.Field{
			zap.String("outer.static", "yes"),
			zap.String("outer.inner.leaf", "value"),
		})
	})

	// Builds the handler the way Open does (from a zap logger's core) to make
	// sure the wiring is what is actually shipped.
	It("works when built from a zap logger's core", func() {
		core := newCaptureCore(zapcore.DebugLevel)
		logger := zap.New(core)

		slogLogger := slog.New(newZapSlogHandler(logger.Core()))
		slogLogger.Warn("via zap logger")

		entry, ok := core.last()
		Expect(ok).To(BeTrue(), "no entry captured")
		Expect(entry.level).To(Equal(zapcore.WarnLevel), "entry = %+v", entry)
		Expect(entry.message).To(Equal("via zap logger"), "entry = %+v", entry)
	})
})
