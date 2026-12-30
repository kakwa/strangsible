package housekeeping

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// HostPruner is the minimal store surface needed by stale-host pruning.
type HostPruner interface {
	PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error)
}

// NewPruneHostsJob returns a housekeeping job that prunes stale hosts according
// to cleanup (with per-project overrides), or nil when pruning is disabled.
// projects is a provider so a git-backed project's reloaded policy is picked up.
func NewPruneHostsJob(pruner HostPruner, cleanup cfg.HostCleanupConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Job {
	sugar := logging.Sugar(logger)
	return newProjectJob(cleanup.Interval, cleanup.Enabled(), projects,
		func(p cfg.ProjectConfig) bool { return p.HostCleanup.Enabled() },
		func(ctx context.Context, project cfg.ProjectConfig) {
			delay := cleanup.Delay
			if project.HostCleanup.Enabled() {
				delay = project.HostCleanup.Delay
			}
			if delay <= 0 {
				return
			}
			removed, err := pruner.PruneHosts(ctx, project.Name, delay)
			if err != nil {
				sugar.Warnw("host pruning failed", "project", project.Name, "error", err)
				return
			}
			if removed > 0 {
				sugar.Infow("pruned stale hosts", "project", project.Name, "hosts", removed)
			}
		})
}
