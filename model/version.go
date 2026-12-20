package store

import (
	"time"

	"github.com/kakwa/strangsible/version"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// VersionRecord is a row in the versions table: one entry per distinct
// schema version applied to this database. Open records the version declared
// in the version package after AutoMigrate, so the table is an audit trail of
// which releases migrated the schema — the golang-migrate schema_migrations
// idea, keyed by the declared version because AutoMigrate has no migration
// numbers of its own.
type VersionRecord struct {
	ID        uint64 `gorm:"primaryKey"`
	Version   string `gorm:"size:64;uniqueIndex"`
	AppliedAt time.Time
}

// TableName pins the table name; gorm's default for VersionRecord would be
// version_records.
func (VersionRecord) TableName() string { return "versions" }

// recordSchemaVersion inserts a versions row for the version declared in the
// version package. The unique index on version makes repeats no-ops, so the
// master and its workers can record the same version without colliding, and
// restarts do not duplicate rows. An empty version is not recorded.
func recordSchemaVersion(gdb *gorm.DB, lg *zap.SugaredLogger) error {
	if version.Version == "" {
		return nil
	}
	rec := VersionRecord{
		Version:   version.Version,
		AppliedAt: time.Now().UTC(),
	}
	res := gdb.Clauses(clause.OnConflict{DoNothing: true}).Create(&rec)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		lg.Infow("schema version recorded", "version", rec.Version)
	}
	return nil
}
