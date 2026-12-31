package auth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"sync"
	"time"
)

// Token is a user-owned API credential; only its hash is stored after creation.
type Token struct {
	Owner      string     `json:"-"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	Expires    *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// TokenStore stores hashed API tokens safely across goroutines.
type TokenStore interface {
	Create(ctx context.Context, owner, name string, ttl time.Duration) (string, *Token, error)
	Lookup(ctx context.Context, raw string) (*Token, error)
	List(ctx context.Context, owner string) ([]*Token, error)
	Remove(ctx context.Context, owner, name string) error
	Close() error
}

const (
	TokenRandomSize   = 32
	UserTokenPrefix   = "ust_"
	WorkerTokenPrefix = "wst_"
	WebhookKeyPrefix  = "whk_"
	WorkerTokenOwner  = "worker" // synthetic owner label; authority comes from project scope
)

// TokenKey returns the stored hash of a raw token.
func TokenKey(raw string) string { return digest(raw) }

func newTokenValue(prefix string) (string, error) {
	raw, err := randomHex(TokenRandomSize)
	if err != nil {
		return "", fmt.Errorf("auth: generate token: %w", err)
	}
	return prefix + raw, nil
}

// NewUserTokenValue returns a fresh raw user token.
func NewUserTokenValue() (string, error) { return newTokenValue(UserTokenPrefix) }

// NewWebhookKeyValue returns a fresh raw webhook key.
func NewWebhookKeyValue() (string, error) { return newTokenValue(WebhookKeyPrefix) }

// WorkerToken is an in-memory, project-scoped token issued to a worker process.
type WorkerToken struct {
	Raw     string
	Owner   string
	Project string
}

// WorkerTokens holds one ephemeral token per project for the server's lifetime.
type WorkerTokens struct {
	mu        sync.Mutex
	byProject map[string]WorkerToken
}

func NewWorkerTokens() *WorkerTokens {
	return &WorkerTokens{byProject: map[string]WorkerToken{}}
}

// Token returns the token for project, creating it on first call.
func (w *WorkerTokens) Token(project string) (WorkerToken, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t, ok := w.byProject[project]; ok {
		return t, nil
	}
	raw, err := newTokenValue(WorkerTokenPrefix)
	if err != nil {
		return WorkerToken{}, err
	}
	t := WorkerToken{Raw: raw, Owner: WorkerTokenOwner, Project: project}
	w.byProject[project] = t
	return t, nil
}

// Lookup finds the token matching raw in constant time.
func (w *WorkerTokens) Lookup(raw string) (WorkerToken, bool) {
	if w == nil {
		return WorkerToken{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range w.byProject {
		if subtle.ConstantTimeCompare([]byte(t.Raw), []byte(raw)) == 1 {
			return t, true
		}
	}
	return WorkerToken{}, false
}
