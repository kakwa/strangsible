package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestLogging(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Logging Suite")
}

var _ = Describe("New", func() {
	It("builds a logger for every valid level", func() {
		for _, lvl := range []string{"debug", "info", "warn", "warning", "error"} {
			l, err := New(lvl)
			Expect(err).NotTo(HaveOccurred())
			Expect(l).NotTo(BeNil())
			_ = l.Sync()
		}
	})

	It("rejects unknown levels", func() {
		for _, lvl := range []string{"", "verbose", "INFO", "Info"} {
			_, err := New(lvl)
			Expect(err).To(HaveOccurred())
		}
	})

	It("emits both ts and an RFC3339 date field", func() {
		var buf bytes.Buffer
		encCfg := zap.NewProductionEncoderConfig()
		encCfg.TimeKey = "ts"
		baseCore := zapcore.NewCore(
			zapcore.NewJSONEncoder(encCfg),
			zapcore.AddSync(&buf),
			zap.InfoLevel,
		)
		logger := WithComponent(zap.New(rfcDateCore{baseCore}), ComponentAPI)
		logger.Infow("hello", "k", "v")

		var entry map[string]any
		Expect(json.Unmarshal(buf.Bytes(), &entry)).To(Succeed())
		Expect(entry).To(HaveKey("ts"))
		Expect(entry["ts"]).To(BeAssignableToTypeOf(float64(0)))
		Expect(entry).To(HaveKey(DateKey))
		dateStr, ok := entry[DateKey].(string)
		Expect(ok).To(BeTrue())
		Expect(dateStr).To(MatchRegexp(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`))
		parsed, err := time.Parse(time.RFC3339Nano, dateStr)
		Expect(err).NotTo(HaveOccurred())
		Expect(parsed.Unix()).To(BeNumerically("~", int64(entry["ts"].(float64)), 1))
		Expect(entry[ComponentKey]).To(Equal(ComponentAPI))
	})
})

var _ = Describe("WithComponent", func() {
	It("tags every entry with the given component", func() {
		core, logs := observer.New(zap.DebugLevel)
		logger := WithComponent(zap.New(core), ComponentAPI)
		logger.Infow("entry")

		entries := logs.All()
		Expect(entries).To(HaveLen(1))
		Expect(entries[0].ContextMap()[ComponentKey]).To(Equal(ComponentAPI))
	})

	It("returns a no-op logger for a nil logger", func() {
		logger := WithComponent(nil, ComponentWorker)
		Expect(logger).NotTo(BeNil())
		logger.Infow("entry")
	})
})

var _ = Describe("WithWorker", func() {
	It("tags every entry with the worker id and pid", func() {
		core, logs := observer.New(zap.DebugLevel)
		WithWorker(zap.New(core), 7).Sugar().Infow("entry")

		entries := logs.All()
		Expect(entries).To(HaveLen(1))
		fields := entries[0].ContextMap()
		Expect(fields[WorkerIDKey]).To(Equal(int64(7)))
		Expect(fields[PIDKey]).To(Equal(int64(os.Getpid())))
	})

	It("keeps the component field set by WithComponent", func() {
		core, logs := observer.New(zap.DebugLevel)
		worker := WithWorker(zap.New(core), 3)
		WithComponent(worker, ComponentWorker).Infow("entry")

		entries := logs.All()
		Expect(entries).To(HaveLen(1))
		fields := entries[0].ContextMap()
		Expect(fields[ComponentKey]).To(Equal(ComponentWorker))
		Expect(fields[WorkerIDKey]).To(Equal(int64(3)))
	})

	It("returns a no-op logger for a nil logger", func() {
		logger := WithWorker(nil, 0)
		Expect(logger).NotTo(BeNil())
		logger.Sugar().Infow("entry")
	})
})
