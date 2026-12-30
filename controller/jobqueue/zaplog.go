package jobqueue

import (
	"context"
	"log/slog"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// zapSlogHandler adapts a zap core to a slog.Handler so the River client's *slog.Logger emits into strangsible's zap
// logger instead of the standard library logging stack.
type zapSlogHandler struct {
	core   zapcore.Core
	groups []string
	fields []zap.Field
}

func newZapSlogHandler(core zapcore.Core) *zapSlogHandler { return &zapSlogHandler{core: core} }

func (h *zapSlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return h.core.Enabled(zapcoreLevel(level))
}

func (h *zapSlogHandler) Handle(_ context.Context, record slog.Record) error {
	fields := make([]zap.Field, len(h.fields), len(h.fields)+record.NumAttrs())
	copy(fields, h.fields)
	record.Attrs(func(attr slog.Attr) bool {
		fields = appendFields(fields, h.groups, attr)
		return true
	})
	entry := zapcore.Entry{Level: zapcoreLevel(record.Level), Time: record.Time, Message: record.Message}
	if ce := h.core.Check(entry, nil); ce != nil {
		ce.Write(fields...)
	}
	return nil
}

func (h *zapSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.fields = appendFields(append([]zap.Field(nil), h.fields...), h.groups, attrs...)
	return &clone
}

func (h *zapSlogHandler) WithGroup(name string) slog.Handler {
	clone := *h
	clone.groups = append(append([]string(nil), h.groups...), name)
	return &clone
}

func zapcoreLevel(level slog.Level) zapcore.Level {
	switch {
	case level >= slog.LevelError:
		return zapcore.ErrorLevel
	case level >= slog.LevelWarn:
		return zapcore.WarnLevel
	case level >= slog.LevelInfo:
		return zapcore.InfoLevel
	default:
		return zapcore.DebugLevel
	}
}

func appendFields(dst []zap.Field, groups []string, attrs ...slog.Attr) []zap.Field {
	for _, attr := range attrs {
		if attr.Value.Kind() == slog.KindGroup {
			sub := append(append([]string(nil), groups...), attr.Key)
			dst = appendFields(dst, sub, attr.Value.Group()...)
			continue
		}
		key := attr.Key
		if len(groups) > 0 {
			key = strings.Join(groups, ".") + "." + attr.Key
		}
		dst = append(dst, zap.Any(key, attr.Value.Any()))
	}
	return dst
}
