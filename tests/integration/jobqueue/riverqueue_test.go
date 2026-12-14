package jobqueue_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/kakwa/strangsible/controller/jobqueue"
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
func openTestClient(t GinkgoTInterface, workers int, run func(ctx context.Context, project, playbook string, runID uint64, check bool) error) *jobqueue.Client {
	t.Helper()
	dsn := testutil.TestDSN(t, "river")
	c, err := jobqueue.Open(context.Background(), dsn, workers, run, zap.NewNop())
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { c.Close() })
	return c
}

var _ = Describe("PlaybookRunArgs", func() {
	It("reports the playbook_run kind", func() {
		Expect((jobqueue.PlaybookRunArgs{}).Kind()).To(Equal(jobKind))
	})
})

var _ = Describe("PlaybookWorker", func() {
	It("forwards the job arguments to the run function", func() {
		var gotTarget, gotPlaybook string
		var gotRunID uint64
		var gotCheck bool
		w := &jobqueue.PlaybookWorker{
			Run: func(_ context.Context, project, playbook string) error {
				gotTarget, gotPlaybook = project, playbook
				return nil
			},
			RunWithID: func(_ context.Context, project, playbook string, runID uint64, check bool) error {
				gotTarget, gotPlaybook, gotRunID, gotCheck = project, playbook, runID, check
				return nil
			},
		}
		job := &river.Job[jobqueue.PlaybookRunArgs]{Args: jobqueue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: 7, Check: true,
		}}
		Expect(w.Work(context.Background(), job)).To(Succeed())
		Expect(gotTarget).To(Equal("home"))
		Expect(gotPlaybook).To(Equal("site.yml"))
		Expect(gotRunID).To(Equal(uint64(7)))
		Expect(gotCheck).To(BeTrue())
	})

	It("propagates errors from the run function so River can retry", func() {
		boom := errors.New("boom")
		w := &jobqueue.PlaybookWorker{Run: func(context.Context, string, string) error { return boom }}
		job := &river.Job[jobqueue.PlaybookRunArgs]{Args: jobqueue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: 7, Check: true,
		}}
		err := w.Work(context.Background(), job)
		Expect(errors.Is(err, boom)).To(BeTrue())
	})

	It("treats a worker without a run function as a misconfiguration, not a retryable error", func() {
		w := &jobqueue.PlaybookWorker{}
		job := &river.Job[jobqueue.PlaybookRunArgs]{Args: jobqueue.PlaybookRunArgs{
			Project: "home", Playbook: "site.yml", RunID: 7, Check: true,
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
		c := openTestClient(GinkgoT(), 2, func(_ context.Context, project, playbook string, _ uint64, _ bool) error {
			calls <- [2]string{project, playbook}
			return nil
		})

		jobID, err := c.EnqueueRun(ctx, "t1", "pb1", 11, false)
		Expect(err).ToNot(HaveOccurred())
		_, err = strconv.ParseInt(jobID, 10, 64)
		Expect(err).ToNot(HaveOccurred())
		_, err = c.EnqueueRun(ctx, "t2", "pb2", 12, false)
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
		c := openTestClient(GinkgoT(), 1, func(context.Context, string, string, uint64, bool) error {
			attempts <- struct{}{}
			return errors.New("always fails")
		})

		_, err := c.EnqueueRun(ctx, "t1", "pb1", 13, false)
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
})

// TestOpenUnreachable covers Open's failure path: the pool is created lazily,
// so the migration is what surfaces the connection error.
var _ = Describe("Open", func() {
	It("returns an error against an unreachable database", func() {
		_, err := jobqueue.Open(context.Background(), "postgres://nobody:nothing@127.0.0.1:1/strangsible", 1,
			func(context.Context, string, string, uint64, bool) error { return nil }, zap.NewNop())
		Expect(err).To(HaveOccurred())
	})
})
