package housekeeping

import (
	"context"
	"sync"
	"time"

	"github.com/kakwa/strangsible/controller/project_manager"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// pullTimeout bounds one periodic git pull so a stalled remote cannot hold
// its loop (and the manager lock the sync takes) forever.
const pullTimeout = 5 * time.Minute

// GitSync keeps git-backed projects' checkouts current between the startup
// sync and hook requests: every project with a positive git.sync_interval is
// pulled to its tracked ref on that interval. After a pull changed the
// checkout, refresh reloads the derived state (the database rows and the
// applier's project view) so playbooks match the fresh checkout.
type GitSync struct {
	syncer  project_manager.Syncer
	refresh func(context.Context) error
	logger  *zap.SugaredLogger
}

// NewGitSync returns the periodic git sync pass. syncer resolves the projects
// and moves their checkouts; refresh reloads derived state after a checkout
// changed. Projects without a positive git.sync_interval are not pulled.
func NewGitSync(syncer project_manager.Syncer, refresh func(context.Context) error, logger *zap.Logger) *GitSync {
	return &GitSync{syncer: syncer, refresh: refresh, logger: logging.Sugar(logger)}
}

// Start runs the pull loops in the background and returns a channel closed
// when they all exit. A nil GitSync yields an already-closed channel. The
// startup sync ran before this started, so the first periodic pull happens
// one interval in.
func (g *GitSync) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if g == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		g.Run(ctx)
	}()
	return done
}

// Run starts one pull loop per project with a positive git.sync_interval and
// waits until every loop has exited (ctx done).
func (g *GitSync) Run(ctx context.Context) {
	if g == nil {
		return
	}
	var wg sync.WaitGroup
	for _, t := range g.syncer.Projects() {
		if !t.Git.IsSet() || t.Git.SyncInterval <= 0 {
			continue
		}
		wg.Add(1)
		go func(name string, interval time.Duration) {
			defer wg.Done()
			g.loop(ctx, name, interval)
		}(t.Name, t.Git.SyncInterval)
	}
	wg.Wait()
}

// loop pulls one project on its interval until ctx is done.
func (g *GitSync) loop(ctx context.Context, name string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.pull(ctx, name)
		}
	}
}

// pull syncs one project and refreshes the derived state when the checkout
// moved. Sync and refresh failures are logged and do not stop the loop: the
// next tick tries again.
func (g *GitSync) pull(ctx context.Context, name string) {
	sctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	_, changed, err := g.syncer.Sync(sctx, name, "")
	if err != nil {
		g.logger.Errorw("periodic project sync failed", "project", name, "error", err)
		return
	}
	if !changed {
		return
	}
	if err := g.refresh(ctx); err != nil {
		g.logger.Errorw("refresh after periodic project sync failed", "project", name, "error", err)
	}
}
