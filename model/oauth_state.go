package store

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/auth"
	"gorm.io/gorm"
)

// OAuthStateRecord is the oauth_states table: short-lived CSRF state tokens
// issued at /login/oauth2 and consumed once at /login/oauth2/callback so any
// server sharing the database can complete a login started on another.
type OAuthStateRecord struct {
	State     string    `gorm:"size:128;primaryKey"`
	ExpiresAt time.Time `gorm:"index;not null"`
}

// TableName pins the table name; gorm's default for OAuthStateRecord would be
// oauth_state_records.
func (OAuthStateRecord) TableName() string { return "oauth_states" }

// OAuthStateStore implements auth.OAuthStateStore on the oauth_states table.
type OAuthStateStore struct {
	db *gorm.DB
}

var _ auth.OAuthStateStore = (*OAuthStateStore)(nil)

// OAuthStates returns the auth.OAuthStateStore backed by this database.
func (d *DB) OAuthStates() *OAuthStateStore {
	return &OAuthStateStore{db: d.gdb}
}

func (s *OAuthStateStore) Save(ctx context.Context, state string, expiresAt time.Time) error {
	now := time.Now().UTC()
	// Best-effort cleanup of expired states so abandoned logins do not accumulate.
	_ = s.db.WithContext(ctx).Where("expires_at <= ?", now).Delete(&OAuthStateRecord{}).Error
	return s.db.WithContext(ctx).Create(&OAuthStateRecord{
		State:     state,
		ExpiresAt: expiresAt.UTC(),
	}).Error
}

func (s *OAuthStateStore) Consume(ctx context.Context, state string) (bool, error) {
	if state == "" {
		return false, nil
	}
	now := time.Now().UTC()
	// Single-statement delete ensures at most one concurrent callback across
	// all servers can consume a given state.
	res := s.db.WithContext(ctx).
		Where("state = ? AND expires_at > ?", state, now).
		Delete(&OAuthStateRecord{})
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected > 0 {
		return true, nil
	}
	// Best-effort cleanup if the state existed but had already expired.
	_ = s.db.WithContext(ctx).Where("state = ? AND expires_at <= ?", state, now).Delete(&OAuthStateRecord{}).Error
	return false, nil
}
