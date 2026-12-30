package housekeeping

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestMaintenance(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Maintenance Suite")
}

type cleanupCall struct {
	project string
	delay   time.Duration
}

type stubStore struct {
	store.Store
	calls []cleanupCall
}

func (s *stubStore) PruneHosts(_ context.Context, project string, delay time.Duration) (int64, error) {
	s.calls = append(s.calls, cleanupCall{project: project, delay: delay})
	return 1, nil
}

var _ = Describe("HostCleanup", func() {
	It("applies per-project delay over the server default", func() {
		st := &stubStore{}
		projects := []cfg.ProjectConfig{
			{Name: "home"},
			{Name: "edge", HostCleanup: cfg.HostCleanupConfig{Delay: 6 * time.Hour}},
		}
		m := NewHostCleanup(st, cfg.HostCleanupConfig{Delay: 24 * time.Hour, Interval: time.Minute},
			func() []cfg.ProjectConfig { return projects }, zap.NewNop())
		Expect(m).NotTo(BeNil())
		m.Once(context.Background())

		Expect(st.calls).To(HaveLen(2))
		Expect(st.calls[0]).To(Equal(cleanupCall{"home", 24 * time.Hour}))
		Expect(st.calls[1]).To(Equal(cleanupCall{"edge", 6 * time.Hour}))
	})

	It("is disabled when no delay is configured", func() {
		st := &stubStore{}
		projects := []cfg.ProjectConfig{{Name: "home"}}
		Expect(NewHostCleanup(st, cfg.HostCleanupConfig{}, func() []cfg.ProjectConfig { return projects }, zap.NewNop())).To(BeNil())

		var m *Task
		m.Once(context.Background())
		m.Run(context.Background())
		Expect(st.calls).To(BeEmpty())
	})
})

var _ = Describe("Task", func() {
	It("runs one pass immediately and one per interval until cancelled", func() {
		var calls int32
		t := newTask(10*time.Millisecond, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := Start(ctx, t)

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
		t := newTask(time.Hour, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		t.Run(ctx)
		Expect(atomic.LoadInt32(&calls)).To(Equal(int32(1)))
	})

	It("Once performs exactly one pass", func() {
		var calls int32
		t := newTask(time.Hour, true, func(context.Context) {
			atomic.AddInt32(&calls, 1)
		})
		t.Once(context.Background())
		Expect(atomic.LoadInt32(&calls)).To(Equal(int32(1)))
	})

	It("Start yields a closed channel for a nil task", func() {
		Expect(Start(context.Background(), nil)).To(BeClosed())
	})

	It("newTask returns nil when the pass is disabled", func() {
		Expect(newTask(time.Minute, false, nil)).To(BeNil())
	})
})

// fakeGitSyncer is a project_manager.Syncer stand-in for the GitSync tests.
type fakeGitSyncer struct {
	mu       sync.Mutex
	projects []cfg.ProjectConfig
	syncs    map[string]int32
	err      error
	changed  bool
}

func (f *fakeGitSyncer) Projects() []cfg.ProjectConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.projects
}

func (f *fakeGitSyncer) Sync(_ context.Context, project, _ string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.syncs == nil {
		f.syncs = map[string]int32{}
	}
	f.syncs[project]++
	return "rev", f.changed, f.err
}

func (f *fakeGitSyncer) count(project string) int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs[project]
}

func (f *fakeGitSyncer) setChanged(changed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed = changed
}

// gitProject returns a project config with the given git sync interval.
func gitProject(name string, interval time.Duration) cfg.ProjectConfig {
	return cfg.ProjectConfig{Name: name, Git: cfg.GitConfig{URL: "https://example.com/" + name + ".git", SyncInterval: interval}}
}

var _ = Describe("GitSync", func() {
	It("pulls only projects with a positive sync_interval, on their interval", func() {
		syncer := &fakeGitSyncer{projects: []cfg.ProjectConfig{
			gitProject("fast", 10*time.Millisecond),
			gitProject("manual", 0),
			{Name: "local"},
		}}
		var refreshes int32
		g := NewGitSync(syncer, func(context.Context) error {
			atomic.AddInt32(&refreshes, 1)
			return nil
		}, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := g.Start(ctx)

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
		syncer := &fakeGitSyncer{projects: []cfg.ProjectConfig{gitProject("site", 10*time.Millisecond)}}
		var refreshes int32
		g := NewGitSync(syncer, func(context.Context) error {
			atomic.AddInt32(&refreshes, 1)
			return nil
		}, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := g.Start(ctx)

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
		syncer := &fakeGitSyncer{projects: []cfg.ProjectConfig{gitProject("site", 10*time.Millisecond)}, err: context.DeadlineExceeded}
		g := NewGitSync(syncer, func(context.Context) error { return nil }, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		done := g.Start(ctx)

		deadline := time.Now().Add(3 * time.Second)
		for syncer.count("site") < 2 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-done
		Expect(syncer.count("site")).To(BeNumerically(">=", 2))
	})

	It("Start yields a closed channel for a nil GitSync", func() {
		var g *GitSync
		Expect(g.Start(context.Background())).To(BeClosed())
	})

	It("Run returns when the context is already cancelled", func() {
		syncer := &fakeGitSyncer{projects: []cfg.ProjectConfig{gitProject("site", time.Hour)}}
		g := NewGitSync(syncer, func(context.Context) error { return nil }, zap.NewNop())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		g.Run(ctx)
		Expect(syncer.count("site")).To(BeZero())
	})
})
