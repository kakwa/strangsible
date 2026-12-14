package housekeeping

import (
	"context"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// NewRetention returns a task that prunes old runs, or nil when retention is
// disabled. projects is a provider rather than a snapshot so a git-backed
// project's reloaded policy is picked up on the next pass.
func NewRetention(st store.Store, conf cfg.RetentionConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Task {
	sugar := logging.Sugar(logger)
	enabled := conf.Enabled()
	for _, t := range projects() {
		if t.Retention.Enabled() {
			enabled = true
			break
		}
	}
	return newTask(conf.Interval, enabled, func(ctx context.Context) {
		for _, project := range projects() {
			policy := store.RetentionPolicy{
				MaxAge:   conf.MaxAge,
				MaxCount: conf.MaxCount,
			}
			if project.Retention.Enabled() {
				policy.MaxAge = project.Retention.MaxAge
				policy.MaxCount = project.Retention.MaxCount
			}
			if !policy.Enabled() {
				continue
			}
			res, err := st.PruneRuns(ctx, project.Name, policy)
			if err != nil {
				sugar.Warnw("run retention failed", "project", project.Name, "error", err)
				continue
			}
			if res.Runs > 0 {
				sugar.Infow("purged old runs",
					"project", project.Name,
					"runs", res.Runs,
					"host_runs", res.HostRuns,
					"task_results", res.TaskResults)
			}
		}
	})
}
