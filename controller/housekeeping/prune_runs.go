package housekeeping

import (
	"context"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// RunPruner is the minimal store surface needed by run pruning.
type RunPruner interface {
	PruneRuns(ctx context.Context, project string, policy store.RetentionPolicy) (store.PruneResult, error)
}

// NewPruneRunsJob returns a housekeeping job that prunes old runs according to
// retention (with per-project overrides), or nil when pruning is disabled.
// projects is a provider so a git-backed project's reloaded policy is picked up.
func NewPruneRunsJob(pruner RunPruner, retention cfg.RetentionConfig, projects func() []cfg.ProjectConfig, logger *zap.Logger) *Job {
	sugar := logging.Sugar(logger)
	return newProjectJob(retention.Interval, retention.Enabled(), projects,
		func(p cfg.ProjectConfig) bool { return p.Retention.Enabled() },
		func(ctx context.Context, project cfg.ProjectConfig) {
			policy := store.RetentionPolicy{MaxAge: retention.MaxAge, MaxCount: retention.MaxCount}
			if project.Retention.Enabled() {
				policy = store.RetentionPolicy{MaxAge: project.Retention.MaxAge, MaxCount: project.Retention.MaxCount}
			}
			if !policy.Enabled() {
				return
			}
			res, err := pruner.PruneRuns(ctx, project.Name, policy)
			if err != nil {
				sugar.Warnw("run pruning failed", "project", project.Name, "error", err)
				return
			}
			if res.Runs > 0 {
				sugar.Infow("pruned old runs",
					"project", project.Name,
					"runs", res.Runs,
					"host_runs", res.HostRuns,
					"task_results", res.TaskResults)
			}
		})
}
