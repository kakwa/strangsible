package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// slowQueryThreshold is the duration above which a query is reported at warn
// level, mirroring the threshold gorm's own logger uses for slow SQL.
const slowQueryThreshold = 200 * time.Millisecond

// gormLogger adapts a zap logger to gorm's logging interface, emitting SQL as
// structured entries. Verbosity follows the zap level: debug logs everything.
type gormLogger struct {
	logger *zap.Logger
}

// newGormLogger returns a gorm logger backed by lg. A nil logger yields a
// logger that discards everything, matching gorm's silent mode.
func newGormLogger(lg *zap.Logger) *gormLogger {
	if lg == nil {
		lg = zap.NewNop()
	}
	return &gormLogger{logger: lg}
}

// LogMode is a no-op: the level is fixed when the zap logger is built, so the
// mode gorm asks for is ignored.
func (l *gormLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }

func (l *gormLogger) Info(_ context.Context, msg string, data ...any) {
	l.log(zap.InfoLevel, msg, data...)
}

func (l *gormLogger) Warn(_ context.Context, msg string, data ...any) {
	l.log(zap.WarnLevel, msg, data...)
}

func (l *gormLogger) Error(_ context.Context, msg string, data ...any) {
	l.log(zap.ErrorLevel, msg, data...)
}

// log forwards one of gorm's Info/Warn/Error calls to zap; gorm's positional
// context values are folded into the message, not treated as key/value fields.
func (l *gormLogger) log(level zapcore.Level, msg string, data ...any) {
	if !l.logger.Core().Enabled(level) {
		return
	}
	if len(data) == 0 {
		l.logger.Log(level, msg)
		return
	}
	l.logger.Log(level, fmt.Sprintf("%s: %v", msg, data))
}

// Trace runs after every gorm statement: errors (except "record not found") at
// error, slow SQL at warn, the rest at debug; the statement is fetched lazily.
func (l *gormLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	elapsed := time.Since(begin)
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
		sql, rows := fc()
		l.logger.Error("gorm query failed",
			zap.String("sql", sql), zap.Int64("rows", rows),
			zap.Duration("elapsed", elapsed), zap.Error(err))
	case elapsed > slowQueryThreshold:
		sql, rows := fc()
		l.logger.Warn("slow gorm query",
			zap.String("sql", sql), zap.Int64("rows", rows),
			zap.Duration("elapsed", elapsed))
	case l.logger.Core().Enabled(zap.DebugLevel):
		sql, rows := fc()
		l.logger.Debug("gorm query",
			zap.String("sql", sql), zap.Int64("rows", rows),
			zap.Duration("elapsed", elapsed))
	}
}
