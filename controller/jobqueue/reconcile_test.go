package jobqueue

import (
	"context"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestJobQueue(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JobQueue Suite")
}

var _ = Describe("Scheduler.reconcile", func() {
	It("ignores duplicate jobs", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		counter := newCallCounter()
		job := Job{Project: "dup", Playbook: "pb", Schedule: "@every 1h"}
		s := New("", func() []Job { return []Job{job, job} }, counter.run, zap.NewNop())

		s.reconcile(ctx)
		s.mu.Lock()
		entries := len(s.entries)
		s.mu.Unlock()
		Expect(entries).To(Equal(1), "duplicate job should be ignored")
		s.stopAll()
	})

	It("skips a job with an invalid schedule", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		counter := newCallCounter()
		s := New("", func() []Job {
			return []Job{{Project: "bad", Playbook: "pb", Schedule: "not-a-schedule"}}
		}, counter.run, zap.NewNop())

		s.reconcile(ctx)
		s.mu.Lock()
		entries := len(s.entries)
		s.mu.Unlock()
		Expect(entries).To(Equal(0), "invalid schedule should be skipped")
		Expect(counter.count("bad/pb")).To(Equal(0), "invalid job must not run")
	})

	It("restarts a job when its schedule changes", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		counter := newCallCounter()
		var mu sync.Mutex
		schedule := "@every 1h"
		s := New("", func() []Job {
			mu.Lock()
			defer mu.Unlock()
			return []Job{{Project: "changing", Playbook: "pb", Schedule: schedule}}
		}, counter.run, zap.NewNop())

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
		var mu sync.Mutex
		jitter := 5 * time.Minute
		s := New("", func() []Job {
			mu.Lock()
			defer mu.Unlock()
			return []Job{{Project: "jittering", Playbook: "pb", Schedule: "@every 1s", Jitter: jitter}}
		}, counter.run, zap.NewNop())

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
