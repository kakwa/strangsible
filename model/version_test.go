package store

import (
	"path/filepath"

	"github.com/kakwa/strangsible/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

var _ = Describe("recordSchemaVersion", func() {
	var gdb *gorm.DB
	var origVersion string

	BeforeEach(func() {
		var err error
		gdb, err = gorm.Open(sqlite.Open(filepath.Join(GinkgoT().TempDir(), "versions.db")), &gorm.Config{})
		Expect(err).NotTo(HaveOccurred())
		Expect(gdb.AutoMigrate(&VersionRecord{})).To(Succeed())
		origVersion = version.Version
	})

	AfterEach(func() {
		// Restore the statically declared version so other specs see it.
		version.Version = origVersion
	})

	It("records a versioned build once", func() {
		version.Version = "9.9.9"
		lg := zap.NewNop().Sugar()
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		// Recording the same version again (a restart, or the worker's second
		// store handle) must not fail or duplicate the row.
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].Version).To(Equal("9.9.9"))
		Expect(rows[0].AppliedAt.IsZero()).To(BeFalse())
	})

	It("records each distinct version", func() {
		lg := zap.NewNop().Sugar()
		version.Version = "1.0.0"
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		version.Version = "2.0.0"
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(HaveLen(2))
	})

	It("skips an empty version", func() {
		lg := zap.NewNop().Sugar()
		version.Version = ""
		Expect(recordSchemaVersion(gdb, lg)).To(Succeed())
		var rows []VersionRecord
		Expect(gdb.Find(&rows).Error).To(Succeed())
		Expect(rows).To(BeEmpty())
	})
})
