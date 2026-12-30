package queue_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/queue"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/riverqueue/river"
	"go.uber.org/zap"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Mirrors of the queue's internal job metadata. They are kept here so the
// integration suite can stay in an external test package.
const (
	jobKind     = "playbook_run"
	maxAttempts = 3
)

func TestJobQueueIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JobQueue Integration Suite")
}

// openTestClient opens the queue against a private, freshly created database
// so the test never contends with (or steals jobs from) another River client.
func openTestClient(t GinkgoTInterface, workers int, run func(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) error) *queue.Client {
	t.Helper()
	dsn := testutil.TestDSN(t, "river")
	c, err := queue.Open(context.Background(), dsn, workers, run, zap.NewNop())
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { c.Close() })
	return c
}

var _ = Describe("PlaybookRunArgs", func() {
	It("reports the playbook_run kind", func() {
		Expect((queue.PlaybookRunArgs{}).Kind()).To(Equal(jobKind))
	})
})

var _ = Describe("PlaybookWorker", func() {
	It("forwards the job arguments to the run function", func() {
		var gotTarget, gotPlaybook string
		var gotRunID uuid.UUID
		var gotCheck bool
		wantRunID := uuid.New()
		w := &queue.PlaybookWorker{
			RunWithID: func(_ context.Context, project, playbook string, runID uuid.UUID, check bool) error {
				gotTarget, gotPlaybook, gotRunID, gotCheck = project, playbook, runID, check
				return nil
			},
		}
		job := &river.Job[queue.PlaybookRunArgs]{Args: queue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: wantRunID, Check: true,
		}}
		Expect(w.Work(context.Background(), job)).To(Succeed())
		Expect(gotTarget).To(Equal("home"))
		Expect(gotPlaybook).To(Equal("site.yml"))
		Expect(gotRunID).To(Equal(wantRunID))
		Expect(gotCheck).To(BeTrue())
	})

	It("propagates errors from the run function so River can retry", func() {
		boom := errors.New("boom")
		w := &queue.PlaybookWorker{RunWithID: func(context.Context, string, string, uuid.UUID, bool) error { return boom }}
		job := &river.Job[queue.PlaybookRunArgs]{Args: queue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: uuid.New(), Check: true,
		}}
		err := w.Work(context.Background(), job)
		Expect(errors.Is(err, boom)).To(BeTrue())
	})

	It("treats a worker without a run function as a misconfiguration, not a retryable error", func() {
		w := &queue.PlaybookWorker{}
		job := &river.Job[queue.PlaybookRunArgs]{Args: queue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: uuid.New(), Check: true,
		}}
		Expect(w.Work(context.Background(), job)).To(HaveOccurred())
	})
})

// TestClientEndToEnd is the full path: open (with migrations), enqueue,
// start, work and stop.
var _ = Describe("Client", func() {
	It("enqueues, works and stops jobs end to end", func() {
		ctx := context.Background()

		calls := make(chan [2]string, 16)
		c := openTestClient(GinkgoT(), 2, func(_ context.Context, project, playbook string, _ uuid.UUID, _ bool) error {
			calls <- [2]string{project, playbook}
			return nil
		})

		jobID, err := c.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())
		_, err = strconv.ParseInt(jobID, 10, 64)
		Expect(err).ToNot(HaveOccurred())
		_, err = c.EnqueueRun(ctx, "t2", "pb2", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())

		Expect(c.Start(ctx)).To(Succeed())

		want := map[[2]string]bool{{"t1", "pb1"}: true, {"t2", "pb2"}: true}
		seen := map[[2]string]bool{}
		timeout := time.After(30 * time.Second)
		for len(seen) < len(want) {
			select {
			case pair := <-calls:
				seen[pair] = true
			case <-timeout:
				Fail(fmt.Sprintf("timed out waiting for jobs, saw %v", seen))
				return
			}
		}

		Expect(c.Stop(ctx)).To(Succeed())
	})

	// TestClientFailedRunRetries checks that a failing run is retried by River
	// before the job is finally discarded.
	It("retries a failing run before the job is finally discarded", func() {
		ctx := context.Background()

		attempts := make(chan struct{}, 16)
		c := openTestClient(GinkgoT(), 1, func(context.Context, string, string, uuid.UUID, bool) error {
			attempts <- struct{}{}
			return errors.New("always fails")
		})

		_, err := c.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())
		Expect(c.Start(ctx)).To(Succeed())

		timeout := time.After(30 * time.Second)
		for n := 0; n < maxAttempts; n++ {
			select {
			case <-attempts:
			case <-timeout:
				Fail(fmt.Sprintf("timed out: %d of %d attempts seen", n, maxAttempts))
				return
			}
		}

		Expect(c.Stop(ctx)).To(Succeed())
	})

	// TestClientInFlightGuard checks that only one run of a (project,
	// playbook) pair is queued at a time: a second enqueue while the first
	// run is still working is rejected, and the pair becomes enqueueable
	// again once the run finishes.
	It("rejects a concurrent run of the same pair and frees it when the run finishes", func() {
		ctx := context.Background()

		started := make(chan struct{}, 8)
		release := make(chan struct{})
		c := openTestClient(GinkgoT(), 1, func(ctx context.Context, _, _ string, _ uuid.UUID, _ bool) error {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		})

		_, err := c.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())
		Expect(c.Start(ctx)).To(Succeed())

		select {
		case <-started:
		case <-time.After(30 * time.Second):
			Fail("timed out waiting for the run to start")
			return
		}

		// The pair is marked in flight: a second run of it is rejected while
		// the first is still working.
		_, err = c.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(errors.Is(err, queue.ErrRunInFlight)).To(BeTrue(), "want ErrRunInFlight, got %v", err)
		// A different pair is unaffected.
		_, err = c.EnqueueRun(ctx, "t2", "pb1", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())

		// Once the run finishes its mark is released and the pair is free.
		close(release)
		Eventually(func() error {
			_, err := c.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
			return err
		}, "30s", "100ms").Should(Succeed(), "the pair should be free after the run finishes")

		Expect(c.Stop(ctx)).To(Succeed())
	})

	It("deduplicates and releases runs across two clients sharing one PostgreSQL database", func() {
		ctx := context.Background()
		dsn := testutil.TestDSN(GinkgoT(), "river")

		// Client A enqueues jobs without working them; Client B works them.
		clientA, err := queue.Open(ctx, dsn, 1, nil, zap.NewNop())
		Expect(err).ToNot(HaveOccurred())
		defer clientA.Close()

		started := make(chan struct{}, 8)
		release := make(chan struct{})
		clientB, err := queue.Open(ctx, dsn, 1, func(ctx context.Context, _, _ string, _ uuid.UUID, _ bool) error {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		}, zap.NewNop())
		Expect(err).ToNot(HaveOccurred())
		defer clientB.Close()
		Expect(clientB.Start(ctx)).To(Succeed())

		_, err = clientA.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(err).ToNot(HaveOccurred())
		Eventually(started, "30s", "50ms").Should(Receive(), "client B should work the run")

		_, err = clientA.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(errors.Is(err, queue.ErrRunInFlight)).To(BeTrue(), "client A must see active run on client B")
		_, err = clientB.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
		Expect(errors.Is(err, queue.ErrRunInFlight)).To(BeTrue(), "client B must see active run")

		close(release)
		Eventually(func() error {
			_, err := clientA.EnqueueRun(ctx, "t1", "pb1", uuid.New(), false)
			return err
		}, "30s", "100ms").Should(Succeed(), "client A should re-enqueue once client B completes")

		Expect(clientB.Stop(ctx)).To(Succeed())
	})
})

// TestOpenUnreachable covers Open's failure path: the pool is created lazily,
// so the migration is what surfaces the connection error.
var _ = Describe("Open", func() {
	It("returns an error against an unreachable database", func() {
		_, err := queue.Open(context.Background(), "postgres://nobody:nothing@127.0.0.1:1/strangsible", 1,
			func(context.Context, string, string, uuid.UUID, bool) error { return nil }, zap.NewNop())
		Expect(err).To(HaveOccurred())
	})
})
