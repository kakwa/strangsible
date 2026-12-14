package housekeeping

import (
	"context"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// NewHostCleanup returns a task that removes stale hosts, or nil when host
// cleanup is disabled. projects is a provider rather than a snapshot so a
// git-backed project's reloaded policy is picked up on the next pass.
func NewHostCleanup(st store.Store, conf cfg.HostCleanupConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Task {
	sugar := logging.Sugar(logger)
	enabled := conf.Enabled()
	for _, t := range projects() {
		if t.HostCleanup.Enabled() {
			enabled = true
			break
		}
	}
	return newTask(conf.Interval, enabled, func(ctx context.Context) {
		for _, project := range projects() {
			delay := conf.Delay
			if project.HostCleanup.Enabled() {
				delay = project.HostCleanup.Delay
			}
			if delay <= 0 {
				continue
			}
			removed, err := st.PruneHosts(ctx, project.Name, delay)
			if err != nil {
				sugar.Warnw("host cleanup failed", "project", project.Name, "error", err)
				continue
			}
			if removed > 0 {
				sugar.Infow("removed stale hosts", "project", project.Name, "hosts", removed)
			}
		}
	})
}
