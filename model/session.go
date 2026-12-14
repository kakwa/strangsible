package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kakwa/strangsible/auth"
	"gorm.io/gorm"
)

// SessionRecord is the sessions table: one row per authenticated UI login.
// TokenHash is the SHA-256 of the raw session token, which is never stored.
// Groups is the JSON-encoded directory group list captured at login; it feeds
// per-project role resolution and is empty for local accounts.
type SessionRecord struct {
	ID        uint64    `gorm:"primaryKey"`
	TokenHash string    `gorm:"column:token_hash;size:64;uniqueIndex;not null"`
	Username  string    `gorm:"size:255;index;not null"`
	Role      string    `gorm:"size:32;not null"`
	Groups    string    `gorm:"size:1024;not null;default:''"`
	CreatedAt time.Time `gorm:"not null"`
	ExpiresAt time.Time `gorm:"index;not null"`
}

// TableName pins the table name; gorm's default for SessionRecord would be
// session_records.
func (SessionRecord) TableName() string { return "sessions" }

// SessionStore implements auth.SessionStore on the sessions table.
type SessionStore struct {
	db *gorm.DB
}

// Sessions returns the auth.SessionStore backed by this database.
func (d *DB) Sessions() *SessionStore {
	return &SessionStore{db: d.gdb}
}

func (s *SessionStore) Create(ctx context.Context, username string, role auth.Role, groups []string) (string, error) {
	raw, err := auth.NewSessionToken()
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(groups)
	if err != nil {
		return "", err
	}
	now := time.Now()
	rec := SessionRecord{
		TokenHash: auth.SessionKey(raw),
		Username:  username,
		Role:      string(role),
		Groups:    string(encoded),
		CreatedAt: now,
		ExpiresAt: now.Add(auth.SessionTTL),
	}
	if err := s.db.WithContext(ctx).Create(&rec).Error; err != nil {
		return "", err
	}
	return raw, nil
}

func (s *SessionStore) Lookup(ctx context.Context, raw string) (*auth.Session, error) {
	var rec SessionRecord
	if err := s.db.WithContext(ctx).
		Where("token_hash = ?", auth.SessionKey(raw)).
		First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, auth.ErrNotFound
		}
		return nil, err
	}
	now := time.Now()
	if now.After(rec.ExpiresAt) {
		// Best-effort cleanup of expired session.
		_ = s.db.WithContext(ctx).Delete(&rec).Error
		return nil, auth.ErrNotFound
	}
	var groups []string
	if rec.Groups != "" {
		// json.Marshal(nil) stores "null"; both decode to no groups.
		if err := json.Unmarshal([]byte(rec.Groups), &groups); err != nil {
			return nil, err
		}
	}
	return &auth.Session{
		Username: rec.Username,
		Role:     auth.Role(rec.Role),
		Groups:   groups,
		Expires:  rec.ExpiresAt,
	}, nil
}

func (s *SessionStore) Destroy(ctx context.Context, raw string) error {
	return s.db.WithContext(ctx).
		Where("token_hash = ?", auth.SessionKey(raw)).
		Delete(&SessionRecord{}).Error
}

func (s *SessionStore) Close() error { return nil }
