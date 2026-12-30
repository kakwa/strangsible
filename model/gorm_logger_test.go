package store

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gorm.io/gorm"
)

func observeGorm(t GinkgoTInterface, level zapcore.Level) (*gormLogger, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(level)
	return newGormLogger(zap.New(core)), logs
}

var _ = Describe("gormLogger.Trace", func() {
	ctx := context.Background()

	It("error is logged at error level", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.DebugLevel)
		err := errors.New("boom")
		lg.Trace(ctx, time.Now().Add(-time.Millisecond), func() (string, int64) {
			return "SELECT * FROM playbook_runs", 3
		}, err)

		Expect(logs.Len()).To(Equal(1))
		e := logs.All()[0]
		Expect(e.Level).To(Equal(zapcore.ErrorLevel))
		fields := e.ContextMap()
		Expect(fields["sql"]).To(Equal("SELECT * FROM playbook_runs"))
		Expect(fields["rows"]).To(Equal(int64(3)))
		Expect(fields["error"]).ToNot(BeNil())
	})

	It("record not found is not logged as an error", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.ErrorLevel)
		lg.Trace(ctx, time.Now(), func() (string, int64) {
			return "SELECT * FROM playbook_runs WHERE id = 1", 0
		}, gorm.ErrRecordNotFound)

		Expect(logs.Len()).To(Equal(0))
	})

	It("slow query is logged at warn level", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.DebugLevel)
		begin := time.Now().Add(-300 * time.Millisecond)
		lg.Trace(ctx, begin, func() (string, int64) {
			return "SELECT slow", 0
		}, nil)

		Expect(logs.Len()).To(Equal(1))
		Expect(logs.All()[0].Level).To(Equal(zapcore.WarnLevel))
	})

	It("fast query is logged at debug level", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.DebugLevel)
		lg.Trace(ctx, time.Now(), func() (string, int64) {
			return "SELECT fast", 1
		}, nil)

		Expect(logs.Len()).To(Equal(1))
		Expect(logs.All()[0].Level).To(Equal(zapcore.DebugLevel))
	})

	It("fast query is suppressed above debug", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.InfoLevel)
		lg.Trace(ctx, time.Now(), func() (string, int64) {
			return "SELECT fast", 1
		}, nil)

		Expect(logs.Len()).To(Equal(0))
	})
})

var _ = Describe("gormLogger levels", func() {
	ctx := context.Background()

	It("info/warn/error forward to zap", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.DebugLevel)
		lg.Info(ctx, "an info")
		lg.Warn(ctx, "a warn")
		lg.Error(ctx, "an error")

		Expect(logs.Len()).To(Equal(3))
		levels := []zapcore.Level{logs.All()[0].Level, logs.All()[1].Level, logs.All()[2].Level}
		want := []zapcore.Level{zapcore.InfoLevel, zapcore.WarnLevel, zapcore.ErrorLevel}
		Expect(levels).To(Equal(want))
	})

	It("info with data folds the data into the message", func() {
		lg, logs := observeGorm(GinkgoT(), zapcore.DebugLevel)
		lg.Info(ctx, "msg", "key", "val")

		Expect(logs.Len()).To(Equal(1))
		Expect(logs.All()[0].Message).To(Equal("msg: [key val]"))
	})
})

var _ = Describe("nil gormLogger", func() {
	It("is a no-op", func() {
		lg := newGormLogger(nil)
		lg.Trace(context.Background(), time.Now(), func() (string, int64) { return "x", 0 }, errors.New("e"))
		lg.Info(context.Background(), "x")
		lg.Warn(context.Background(), "x")
		lg.Error(context.Background(), "x")
	})
})
