package store

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var _ = Describe("Open", func() {
	// WithQueryLogger installs the zap-backed logger on the gorm handle:
	// opening a store (which migrates the schema) must emit SQL entries into
	// the buffer the logger writes to.
	It("routes SQL through the query logger", func() {
		var buf bytes.Buffer
		core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&buf), zapcore.DebugLevel)
		lg := zap.New(core)

		d, err := Open(context.Background(), filepath.Join(GinkgoT().TempDir(), "strangsible.db"), WithQueryLogger(lg))
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()

		out := buf.String()
		Expect(out).To(Or(ContainSubstring("CREATE TABLE"), ContainSubstring("SELECT")))
	})

	// A store opened without a query logger must not log SQL (the legacy
	// silent behavior tests rely on).
	It("is silent without a query logger", func() {
		// A no-op component logger keeps Open's own messages quiet; the query
		// logger is left unset so gorm falls back to its silent default.
		var buf bytes.Buffer
		core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&buf), zapcore.DebugLevel)
		d, err := Open(context.Background(), filepath.Join(GinkgoT().TempDir(), "strangsible.db"), WithLogger(zap.New(core)))
		Expect(err).ToNot(HaveOccurred())
		defer d.Close()

		got := strings.ToLower(buf.String())
		Expect(got).ToNot(Or(ContainSubstring("create table"), ContainSubstring("select")))
	})
})
