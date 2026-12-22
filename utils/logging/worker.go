package logging

import (
	"os"

	"go.uber.org/zap"
)

// Structured fields shared by the master's worker-manager logs and the
// worker process logs, so entries from both sides can be correlated.
const (
	WorkerIDKey = "worker_id"
	PIDKey      = "pid"
)

// WithWorker tags every entry with the worker's stable slot id and OS pid; apply
// it once at worker startup. A nil logger yields a no-op logger.
func WithWorker(logger *zap.Logger, workerID int) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger.With(zap.Int(WorkerIDKey, workerID), zap.Int(PIDKey, os.Getpid()))
}
