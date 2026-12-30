package logging

import (
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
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
