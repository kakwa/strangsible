package logging

import "go.uber.org/zap"

// ComponentKey is the structured field used to identify the subsystem that
// emitted a log entry.
const ComponentKey = "component"

// Component names used in the component field. Keep them stable: log consumers
// filter and group by these values.
const (
	ComponentAPI           = "api"
	ComponentAuth          = "auth"
	ComponentRiverQueue    = "riverqueue"
	ComponentAnsibleRunner = "ansible_runner"
	ComponentDB            = "db"
	ComponentWorker        = "worker"
	ComponentWorkerManager = "worker-manager"
	ComponentConfig        = "config"
)

// Sugar converts a zap logger into a sugared logger. A nil logger yields a
// no-op sugared logger.
func Sugar(logger *zap.Logger) *zap.SugaredLogger {
	if logger == nil {
		return zap.NewNop().Sugar()
	}
	return logger.Sugar()
}

// WithComponent returns a sugared logger that tags every entry with the given
// component.
func WithComponent(logger *zap.Logger, component string) *zap.SugaredLogger {
	if logger == nil {
		return zap.NewNop().Sugar()
	}
	return logger.With(zap.String(ComponentKey, component)).Sugar()
}
