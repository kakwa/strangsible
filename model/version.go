package store

import (
	"time"

	"github.com/kakwa/strangsible/version"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// VersionRecord is a versions-table row: one entry per distinct schema version
// applied to this database, an audit trail Open records after AutoMigrate.
type VersionRecord struct {
	ID        uint64 `gorm:"primaryKey"`
	Version   string `gorm:"size:64;uniqueIndex"`
	AppliedAt time.Time
}

// TableName pins the table name; gorm's default for VersionRecord would be
// version_records.
func (VersionRecord) TableName() string { return "versions" }

// recordSchemaVersion inserts a versions row for the version package's version.
// The unique index makes repeats no-ops; an empty version is not recorded.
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
