// Package sqlitedsn normalizes the SQLite DSN forms accepted in server.yml so
// the store and the job queue open the same file with identical semantics.
package sqlitedsn

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

// pragmas enable foreign keys, a busy timeout, WAL journaling and immediate
// locking; both pools must use them or the shared file corrupts on writes.
const pragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"

func stripScheme(dsn string) string {
	s := strings.TrimSpace(dsn)
	lower := strings.ToLower(s)
	for _, prefix := range []string{"sqlite3://", "sqlite://"} {
		if strings.HasPrefix(lower, prefix) {
			return s[len(prefix):]
		}
	}
	return s
}

// DSN normalizes a configured SQLite DSN — a bare file path, a file: URI, or
// a sqlite:// / sqlite3:// URI — into a driver URL with the pragmas appended.
func DSN(dsn string) string {
	s := stripScheme(dsn)
	if !strings.HasPrefix(s, "file:") {
		s = "file:" + s
	}
	if strings.Contains(s, "?") {
		return s + "&" + pragmas
	}
	return s + "?" + pragmas
}

// FilePath resolves a configured database DSN to the absolute path of a local
// SQLite file, or "" for PostgreSQL / empty / in-memory DSNs.
func FilePath(dsn string) (string, error) {
	s := strings.TrimSpace(dsn)
	lower := strings.ToLower(s)
	if s == "" || strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return "", nil
	}
	s = stripScheme(s)
	var path string
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("parse database DSN %q: %w", dsn, err)
		}
		path = u.Path
	} else {
		path, _, _ = strings.Cut(s, "?")
	}
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}
