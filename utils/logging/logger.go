// Package logging builds strangsible's zap loggers and component/worker tags.
package logging

import (
	"fmt"
	"os"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Structured field keys shared across master and worker logs.
const (
	DateKey      = "date"
	ComponentKey = "component"
	WorkerIDKey  = "worker_id"
	PIDKey       = "pid"
)

// Component names used in the component field.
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

// New builds a JSON logger on stderr at the given level.
func New(level string) (*zap.Logger, error) {
	var lvl zapcore.Level
	switch level {
	case "debug":
		lvl = zap.DebugLevel
	case "info":
		lvl = zap.InfoLevel
	case "warn", "warning":
		lvl = zap.WarnLevel
	case "error":
		lvl = zap.ErrorLevel
	default:
		return nil, fmt.Errorf("unknown log level %q", level)
	}
	conf := zap.NewProductionConfig()
	conf.Level = zap.NewAtomicLevelAt(lvl)
	conf.EncoderConfig.TimeKey = "ts"
	return conf.Build(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return rfcDateCore{core}
	}))
}

// rfcDateCore wraps a zapcore.Core to emit an RFC 3339 UTC timestamp in
// addition to the epoch "ts" field.
type rfcDateCore struct {
	zapcore.Core
}

func (c rfcDateCore) With(fields []zapcore.Field) zapcore.Core {
	return rfcDateCore{c.Core.With(fields)}
}

func (c rfcDateCore) Check(ent zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Core.Check(ent, nil) != nil {
		return ce.AddCore(ent, c)
	}
	return ce
}

const rfc3339Millis = "2006-01-02T15:04:05.000Z07:00"

func (c rfcDateCore) Write(ent zapcore.Entry, fields []zapcore.Field) error {
	withDate := make([]zapcore.Field, 0, len(fields)+1)
	withDate = append(withDate, zap.String(DateKey, ent.Time.UTC().Format(rfc3339Millis)))
	withDate = append(withDate, fields...)
	return c.Core.Write(ent, withDate)
}

// Sugar converts a zap logger into a sugared logger; nil yields a no-op logger.
func Sugar(logger *zap.Logger) *zap.SugaredLogger {
	if logger == nil {
		return zap.NewNop().Sugar()
	}
	return logger.Sugar()
}

// WithComponent returns a sugared logger that tags every entry with component.
func WithComponent(logger *zap.Logger, component string) *zap.SugaredLogger {
	if logger == nil {
		return zap.NewNop().Sugar()
	}
	return logger.With(zap.String(ComponentKey, component)).Sugar()
}

// WithWorker tags every entry with the worker's slot id and OS pid; nil yields a no-op logger.
func WithWorker(logger *zap.Logger, workerID int) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	return logger.With(zap.Int(WorkerIDKey, workerID), zap.Int(PIDKey, os.Getpid()))
}
