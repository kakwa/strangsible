package auth

import (
	"context"
	"fmt"
	"time"
)

// Token is one user-owned API credential; tokens are global across projects. The raw value is
// returned only at creation; afterwards only its hash is known.
type Token struct {
	Owner      string     `json:"-"` // the user the token belongs to
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"` // first chars of the raw value, for display
	CreatedAt  time.Time  `json:"created_at"`
	Expires    *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// TokenStore stores API tokens; implementations must be concurrency-safe and must
// never store or return the raw value. Production implementation: db.TokenStore.
type TokenStore interface {
	// Create generates a token for owner under the given name, returning the raw value (shown
	// once) and the record; ttl <= 0 never expires. Fails on a duplicate name for the owner.
	Create(ctx context.Context, owner, name string, ttl time.Duration) (string, *Token, error)
	// Lookup validates a raw token (from an Authorization header, say) and
	// returns its record, or ErrNotFound. It records the use.
	Lookup(ctx context.Context, raw string) (*Token, error)
	// List returns owner's tokens by name; empty owner lists the ownerless
	// tokens, created when management ran without a user identity.
	List(ctx context.Context, owner string) ([]*Token, error)
	// Remove deletes owner's token with the given name, or ErrNotFound.
	Remove(ctx context.Context, owner, name string) error
	Close() error
}

// TokenPrefix marks a raw token; TokenRandomSize is how many bytes of
// randomness a raw token carries.
const (
	TokenPrefix     = "st_"
	TokenRandomSize = 32
)

// TokenKey is the stored form of a raw token.
func TokenKey(raw string) string { return digest(raw) }

// NewTokenValue returns a fresh raw token.
func NewTokenValue() (string, error) {
	raw, err := randomHex(TokenRandomSize)
	if err != nil {
		return "", fmt.Errorf("auth: generate token: %w", err)
	}
	return TokenPrefix + raw, nil
}
