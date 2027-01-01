package housekeeping

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestHousekeeping(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Housekeeping Suite")
}

type pruneHostsCall struct {
	project string
	delay   time.Duration
}

type stubHostPruner struct {
	calls []pruneHostsCall
}

func (s *stubHostPruner) PruneHosts(_ context.Context, project string, delay time.Duration) (int64, error) {
	s.calls = append(s.calls, pruneHostsCall{project: project, delay: delay})
	return 1, nil
}

var _ = Describe("PruneHostsJob", func() {
	It("applies per-project delay over the server default", func() {
		st := &stubHostPruner{}
		projects := []cfg.ProjectConfig{
			{Name: "home"},
			{Name: "edge", HostCleanup: cfg.HostCleanupConfig{Delay: 6 * time.Hour}},
		}
		j := NewPruneHostsJob(st, cfg.HostCleanupConfig{Delay: 24 * time.Hour, Interval: time.Minute},
			func() []cfg.ProjectConfig { return projects }, zap.NewNop())
		Expect(j).NotTo(BeNil())
		j.Once(context.Background())

		Expect(st.calls).To(HaveLen(2))
		Expect(st.calls[0]).To(Equal(pruneHostsCall{"home", 24 * time.Hour}))
		Expect(st.calls[1]).To(Equal(pruneHostsCall{"edge", 6 * time.Hour}))
	})

	It("is disabled when no delay is configured", func() {
		st := &stubHostPruner{}
		projects := []cfg.ProjectConfig{{Name: "home"}}
		Expect(NewPruneHostsJob(st, cfg.HostCleanupConfig{}, func() []cfg.ProjectConfig { return projects }, zap.NewNop())).To(BeNil())

		var j *Job
		j.Once(context.Background())
		j.Run(context.Background())
		Expect(st.calls).To(BeEmpty())
	})
})

var _ = Describe("Job", func() {
	It("runs one pass immediately and one per interval until cancelled", func() {
		var calls int32
		j := newJob(10*time.Millisecond, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := j.Start(ctx)

		deadline := time.Now().Add(3 * time.Second)
		for atomic.LoadInt32(&calls) < 3 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-done
		Expect(atomic.LoadInt32(&calls)).To(BeNumerically(">=", 3))
	})

	It("returns immediately when the context is already cancelled", func() {
		var calls int32
		j := newJob(time.Hour, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		j.Run(ctx)
		Expect(atomic.LoadInt32(&calls)).To(Equal(int32(1)))
	})

	It("Once performs exactly one pass", func() {
		var calls int32
		j := newJob(time.Hour, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		j.Once(context.Background())
		Expect(atomic.LoadInt32(&calls)).To(Equal(int32(1)))
	})

	It("Start yields a closed channel for a nil job", func() {
		var j *Job
		Expect(j.Start(context.Background())).To(BeClosed())
	})

	It("newJob returns nil when the pass is disabled", func() {
		Expect(newJob(time.Minute, false, nil)).To(BeNil())
	})
})

// fakeProjectSyncer is a projects.Syncer stand-in for the SyncProjectsJob tests.
type fakeProjectSyncer struct {
	mu       sync.Mutex
	projects []cfg.ProjectConfig
	syncs    map[string]int32
	lastSync map[string]time.Time
	err      error
	changed  bool
}

func (f *fakeProjectSyncer) Projects() []cfg.ProjectConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.projects
}

func (f *fakeProjectSyncer) Sync(_ context.Context, project, _ string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.syncs == nil {
		f.syncs = map[string]int32{}
	}
	f.syncs[project]++
	if f.err == nil {
		if f.lastSync == nil {
			f.lastSync = map[string]time.Time{}
		}
		f.lastSync[project] = time.Now()
	}
	return "rev", f.changed, f.err
}

func (f *fakeProjectSyncer) LastSync(project string) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ts, ok := f.lastSync[project]
	return ts, ok
}

func (f *fakeProjectSyncer) count(project string) int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs[project]
}

func (f *fakeProjectSyncer) setChanged(changed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed = changed
}

// gitProject returns a project config with the given git sync interval.
func gitProject(name string, interval time.Duration) cfg.ProjectConfig {
	return cfg.ProjectConfig{Name: name, Git: cfg.GitConfig{URL: "https://example.com/" + name + ".git", SyncInterval: interval}}
}

var _ = Describe("SyncProjectsJob", func() {
	It("pulls only projects with a positive sync_interval, on their interval", func() {
		syncer := &fakeProjectSyncer{projects: []cfg.ProjectConfig{
			gitProject("fast", 10*time.Millisecond),
			gitProject("manual", 0),
			{Name: "local"},
		}}
		var refreshes int32
		j := NewSyncProjectsJob(syncer, func(context.Context) error {
			atomic.AddInt32(&refreshes, 1)
			return nil
		}, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := j.Start(ctx)

		deadline := time.Now().Add(3 * time.Second)
		for syncer.count("fast") < 2 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-done
		Expect(syncer.count("fast")).To(BeNumerically(">=", 2))
		Expect(syncer.count("manual")).To(BeZero())
		Expect(syncer.count("local")).To(BeZero())
	})

	It("refreshes only when a pull changed the checkout", func() {
		syncer := &fakeProjectSyncer{projects: []cfg.ProjectConfig{gitProject("site", 10*time.Millisecond)}}
		var refreshes int32
		j := NewSyncProjectsJob(syncer, func(context.Context) error {
			atomic.AddInt32(&refreshes, 1)
			return nil
		}, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := j.Start(ctx)

		deadline := time.Now().Add(3 * time.Second)
		for syncer.count("site") < 2 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		Expect(atomic.LoadInt32(&refreshes)).To(BeZero())

		syncer.setChanged(true)
		deadline = time.Now().Add(3 * time.Second)
		for atomic.LoadInt32(&refreshes) < 1 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-done
		Expect(atomic.LoadInt32(&refreshes)).To(BeNumerically(">=", 1))
	})

	It("keeps pulling after a sync or refresh failure", func() {
		syncer := &fakeProjectSyncer{projects: []cfg.ProjectConfig{gitProject("site", 10*time.Millisecond)}, err: context.DeadlineExceeded}
		j := NewSyncProjectsJob(syncer, func(context.Context) error { return nil }, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := j.Start(ctx)

		deadline := time.Now().Add(3 * time.Second)
		for syncer.count("site") < 2 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-done
		Expect(syncer.count("site")).To(BeNumerically(">=", 2))
	})

	It("Start yields a closed channel for a nil SyncProjectsJob", func() {
		var j *SyncProjectsJob
		Expect(j.Start(context.Background())).To(BeClosed())
	})

	It("Run returns when the context is already cancelled", func() {
		syncer := &fakeProjectSyncer{projects: []cfg.ProjectConfig{gitProject("site", time.Hour)}}
		j := NewSyncProjectsJob(syncer, func(context.Context) error { return nil }, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		j.Run(ctx)
		Expect(syncer.count("site")).To(BeZero())
	})
})
