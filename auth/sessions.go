package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"
)

// SessionTTL is how long a UI session stays valid after it is created.
const SessionTTL = 12 * time.Hour

// Session is one authenticated UI login; Role is fixed at login.
// Groups holds directory (LDAP/OAuth2) memberships from login; empty for locals.
type Session struct {
	Username string
	Role     Role
	Groups   []string
	Expires  time.Time
}

// SessionStore stores UI sessions. Implementations must be safe for
// concurrent use and must never store or return the raw session token value.
type SessionStore interface {
	// Create stores a new session for username with the given role and
	// groups and returns its random token, stored only as a hash.
	Create(ctx context.Context, username string, role Role, groups []string) (string, error)
	// Lookup returns the session for raw token, or ErrNotFound if the token
	// is unknown or expired.
	Lookup(ctx context.Context, raw string) (*Session, error)
	// Destroy removes the session for raw token. Unknown tokens are ignored.
	Destroy(ctx context.Context, raw string) error
	Close() error
}

// digest is the stored form of a raw credential: its SHA-256 hex digest.
// Stores keep only the digest, never the raw value.
func digest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// randomHex returns n crypto-random bytes encoded as hex.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// SessionKey is the stored form of a raw session token.
func SessionKey(raw string) string { return digest(raw) }

// NewSessionToken returns a fresh raw session token.
func NewSessionToken() (string, error) {
	raw, err := randomHex(32)
	if err != nil {
		return "", fmt.Errorf("auth: generate session token: %w", err)
	}
	return raw, nil
}
