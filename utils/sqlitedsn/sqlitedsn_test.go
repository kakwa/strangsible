package sqlitedsn

import "testing"

const want = "file:river.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"

func TestDSN(t *testing.T) {
	cases := []struct{ in, out string }{
		{"sqlite://river.db", want},
		{"sqlite3://river.db", want},
		{"SQLITE://river.db", want},
		{"river.db", want},
		{"file:river.db", want},
		// Regression: a file: URI must not be double-prefixed.
		{"file:/var/lib/strangsible/strangsible.db", "file:/var/lib/strangsible/strangsible.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"},
		{"river.db?cache=private", "file:river.db?cache=private&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"},
		{"file:river.db?cache=private", "file:river.db?cache=private&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"},
	}
	for _, c := range cases {
		if got := DSN(c.in); got != c.out {
			t.Errorf("DSN(%q) = %q, want %q", c.in, got, c.out)
		}
	}
}
