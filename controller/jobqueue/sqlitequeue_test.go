package jobqueue

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/utils/sqlitedsn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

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
})
