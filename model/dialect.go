package store

import (
	"fmt"
	"strings"

	"github.com/kakwa/strangsible/utils/sqlitedsn"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// dialect is the resolved SQL flavor for one configured DSN.
type dialect struct {
	// name is "postgres" or "sqlite"; it identifies the flavor so callers can
	// apply flavor-specific migration steps.
	name string
	// open is the gorm dialector for the resolved flavor.
	open gorm.Dialector
}

// dialectorFor returns the gorm dialector matching dsn, so one binary serves
// either backend: a postgres:// URI selects PostgreSQL, anything else SQLite.
func dialectorFor(dsn string) (dialect, error) {
	s := strings.TrimSpace(dsn)
	if s == "" {
		return dialect{}, fmt.Errorf("empty database DSN")
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		// pgx needs the scheme, so pass the DSN through unchanged.
		return dialect{name: "postgres", open: postgres.Open(s)}, nil
	}
	// sqlitedsn.DSN strips any sqlite:// scheme and appends the shared pragmas.
	return dialect{name: "sqlite", open: sqlite.Open(sqlitedsn.DSN(s))}, nil
}
