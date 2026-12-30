package housekeeping

import (
	"context"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// RunPruner is the minimal store surface needed by run retention.
type RunPruner interface {
	PruneRuns(ctx context.Context, project string, policy store.RetentionPolicy) (store.PruneResult, error)
}

// NewRetention returns a task pruning old runs, or nil when retention is disabled; projects is a provider rather than
// a snapshot so a git-backed project's reloaded policy is picked up on the next pass.
func NewRetention(st RunPruner, conf cfg.RetentionConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Task {
	sugar := logging.Sugar(logger)
	return newProjectTask(conf.Interval, conf.Enabled(), projects,
		func(p cfg.ProjectConfig) bool { return p.Retention.Enabled() },
		func(ctx context.Context, project cfg.ProjectConfig) {
			policy := store.RetentionPolicy{MaxAge: conf.MaxAge, MaxCount: conf.MaxCount}
			if project.Retention.Enabled() {
				policy = store.RetentionPolicy{MaxAge: project.Retention.MaxAge, MaxCount: project.Retention.MaxCount}
			}
			if !policy.Enabled() {
				return
			}
			res, err := st.PruneRuns(ctx, project.Name, policy)
			if err != nil {
				sugar.Warnw("run retention failed", "project", project.Name, "error", err)
				return
			}
			if res.Runs > 0 {
				sugar.Infow("purged old runs",
					"project", project.Name,
					"runs", res.Runs,
					"host_runs", res.HostRuns,
					"task_results", res.TaskResults)
			}
		})
}
