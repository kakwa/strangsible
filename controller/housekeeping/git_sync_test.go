package housekeeping

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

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
