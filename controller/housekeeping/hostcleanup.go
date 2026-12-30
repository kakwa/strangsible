package housekeeping

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// HostPruner is the minimal store surface needed by host cleanup.
type HostPruner interface {
	PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error)
}

// NewHostCleanup returns a task removing stale hosts, or nil when host cleanup is disabled; projects is a provider
// rather than a snapshot so a git-backed project's reloaded policy is picked up on the next pass.
func NewHostCleanup(st HostPruner, conf cfg.HostCleanupConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Task {
	sugar := logging.Sugar(logger)
	return newProjectTask(conf.Interval, conf.Enabled(), projects,
		func(p cfg.ProjectConfig) bool { return p.HostCleanup.Enabled() },
		func(ctx context.Context, project cfg.ProjectConfig) {
			delay := conf.Delay
			if project.HostCleanup.Enabled() {
				delay = project.HostCleanup.Delay
			}
			if delay <= 0 {
				return
			}
			removed, err := st.PruneHosts(ctx, project.Name, delay)
			if err != nil {
				sugar.Warnw("host cleanup failed", "project", project.Name, "error", err)
				return
			}
			if removed > 0 {
				sugar.Infow("removed stale hosts", "project", project.Name, "hosts", removed)
			}
		})
}
