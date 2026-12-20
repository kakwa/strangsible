// Package version carries the build information of the strangsible server.
// Version is statically declared below and is the single source of truth for
// the current release: the Makefile's tag target reads it from this file to
// name the release tag, and `make build` stamps it into the binary via
// -ldflags. Nothing is derived from git.
package version

import "fmt"

// Version is the release version of this tree, e.g. "0.1.0" (no "v" prefix).
// Bump it together with the CHANGELOG entry when cutting a release; `make
// tag` reads the value from here.
var Version = "0.1.0"

// Date is the build timestamp, RFC 3339 in UTC. It is stamped into the
// binary at build time (make build); a plain `go build` leaves the default.
var Date = "unknown"

// String returns the one-line version report printed by the CLI's version
// subcommand, e.g. "strangsible 0.1.0 (2026-12-20T10:00:00Z)".
func String() string {
	return fmt.Sprintf("strangsible %s (%s)", Version, Date)
}
