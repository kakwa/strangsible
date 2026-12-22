// Package sqlitedsn normalizes the SQLite DSN forms accepted in server.yml so
// the store and the job queue open the same file with identical semantics.
package sqlitedsn

import "strings"

// pragmas enable foreign keys, a busy timeout, WAL journaling and immediate
// locking; both pools must use them or the shared file corrupts on writes.
const pragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"

// DSN normalizes a configured SQLite DSN — a bare file path, a file: URI, or
// a sqlite:// / sqlite3:// URI — into a driver URL with the pragmas appended.
func DSN(dsn string) string {
	s := strings.TrimSpace(dsn)
	lower := strings.ToLower(s)
	for _, prefix := range []string{"sqlite3://", "sqlite://"} {
		if strings.HasPrefix(lower, prefix) {
			s = s[len(prefix):]
			break
		}
	}
	if !strings.HasPrefix(s, "file:") {
		s = "file:" + s
	}
	if strings.Contains(s, "?") {
		return s + "&" + pragmas
	}
	return s + "?" + pragmas
}
