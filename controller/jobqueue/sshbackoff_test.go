package jobqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.uber.org/zap"
)

// jobRowFor builds a job row whose encoded args name the given pair, the way
// River hands job state to the error handler.
func jobRowFor(project, playbook string) *rivertype.JobRow {
	args, err := json.Marshal(PlaybookRunArgs{Project: project, Playbook: playbook, RunID: uuid.MustParse("01940000-0000-7000-8000-000000000042")})
	if err != nil {
		panic(err)
	}
	return &rivertype.JobRow{ID: 1, Attempt: 1, MaxAttempts: 3, EncodedArgs: args}
}

type stubBackend struct {
	enqueued  []string
	canceled  []string
	staleMax  time.Duration
	staleCall int
}

func (b *stubBackend) EnqueueRun(_ context.Context, project, playbook string, _ uuid.UUID, _ bool) (string, error) {
	b.enqueued = append(b.enqueued, project+"/"+playbook)
	return "1", nil
}

func (b *stubBackend) CancelRun(_ context.Context, jobID string) error {
	b.canceled = append(b.canceled, jobID)
	return nil
}

func (b *stubBackend) CancelStale(_ context.Context, maxAge time.Duration) (int64, error) {
	b.staleCall++
	b.staleMax = maxAge
	return 0, nil
}

func (b *stubBackend) Start(context.Context) error { return nil }
func (b *stubBackend) Stop(context.Context) error  { return nil }
func (b *stubBackend) Close()                      {}

var _ = Describe("Client.ScheduledRunAllowed", func() {
	It("pauses a pair after an SSH failure and resumes after recovery", func() {
		c := newClient(&stubBackend{}, zap.NewNop().Sugar())

		Expect(c.ScheduledRunAllowed("demo", "bootstrap")).To(BeTrue(), "fresh run should be allowed")
		c.recordSSHFailure("demo", "bootstrap")
		Expect(c.ScheduledRunAllowed("demo", "bootstrap")).To(BeFalse(), "scheduled run should be paused after an SSH failure")
		Expect(c.ScheduledRunAllowed("other", "bootstrap")).To(BeTrue(), "backoff must be scoped to one project/playbook pair")

		c.clearSSHBackoff("demo", "bootstrap")
		Expect(c.ScheduledRunAllowed("demo", "bootstrap")).To(BeTrue(), "scheduled run should resume after SSH recovery")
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

		res := h.HandleError(ctx, jobRowFor("demo", "bootstrap"), fmt.Errorf("run failed: %w", ansible_playbook_wrapper.ErrSSHConnection))
		Expect(res).NotTo(BeNil(), "SSH failure must be canceled")
		Expect(res.SetCancelled).To(BeTrue())
		Expect(h.HandleError(ctx, jobRowFor("demo", "bootstrap"), errors.New("ordinary playbook failure"))).To(BeNil(), "ordinary failure should use River's retry policy")
		Expect(h.HandlePanic(ctx, jobRowFor("demo", "bootstrap"), "boom", "")).To(BeNil(), "panic should use River's retry policy")
	})

	It("releases the in-flight mark only when the job will not run again", func() {
		c := newClient(&stubBackend{}, zap.NewNop().Sugar())
		h := &sshConnectionErrorHandler{client: c}
		ctx := context.Background()

		// Canceled SSH failure: terminal, released immediately.
		c.inFlight[runKey("demo", "bootstrap")] = struct{}{}
		Expect(h.HandleError(ctx, jobRowFor("demo", "bootstrap"),
			fmt.Errorf("run failed: %w", ansible_playbook_wrapper.ErrSSHConnection))).NotTo(BeNil())
		Expect(c.inFlight).NotTo(HaveKey(runKey("demo", "bootstrap")), "canceled run must release its mark")

		// Ordinary error on the last attempt: River discards the job, so the
		// mark must be released or the pair stays blocked forever.
		c.inFlight[runKey("demo", "site")] = struct{}{}
		last := jobRowFor("demo", "site")
		last.Attempt = last.MaxAttempts
		Expect(h.HandleError(ctx, last, errors.New("ordinary playbook failure"))).To(BeNil())
		Expect(c.inFlight).NotTo(HaveKey(runKey("demo", "site")), "discarded run must release its mark")

		// Ordinary error with attempts left: the retry runs with the same
		// mark, so it must be kept.
		c.inFlight[runKey("demo", "other")] = struct{}{}
		Expect(h.HandleError(ctx, jobRowFor("demo", "other"), errors.New("ordinary playbook failure"))).To(BeNil())
		Expect(c.inFlight).To(HaveKey(runKey("demo", "other")), "a retryable run keeps its mark")
	})
})

var _ = Describe("Client.CancelStaleRuns", func() {
	It("delegates to the backend with the given max age", func() {
		b := &stubBackend{}
		c := newClient(b, zap.NewNop().Sugar())

		_, err := c.CancelStaleRuns(context.Background(), 3*time.Minute)
		Expect(err).NotTo(HaveOccurred(), "CancelStaleRuns")
		Expect(b.staleCall).To(Equal(1), "backend should get exactly one call")
		Expect(b.staleMax).To(Equal(3*time.Minute), "backend should see the given max age")
	})
})

// Keep the handler interface assertion here so signature changes are caught:
// the handler is wired as a pointer because it references the queue client.
var _ river.ErrorHandler = &sshConnectionErrorHandler{}
