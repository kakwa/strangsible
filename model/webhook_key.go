package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"gorm.io/gorm"
)

// WebhookKeyRecord is the webhook_keys table: one row per project-scoped
// webhook key. KeyHash is the SHA-256 of the raw key, which is never stored.
type WebhookKeyRecord struct {
	ID         uint64     `gorm:"primaryKey" json:"-"`
	ProjectID  uint64     `gorm:"not null;uniqueIndex:idx_webhook_keys_project_name,priority:1;index" json:"-"`
	Project    Project    `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;" json:"-"`
	Name       string     `gorm:"size:255;not null;uniqueIndex:idx_webhook_keys_project_name,priority:2" json:"name"`
	KeyHash    string     `gorm:"column:key_hash;size:64;not null;uniqueIndex" json:"-"`
	Prefix     string     `gorm:"size:32;not null" json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// TableName pins the table name to webhook_keys.
func (WebhookKeyRecord) TableName() string { return "webhook_keys" }

// ErrWebhookKeyExists is returned when creating a webhook key whose name
// already exists on the project.
var ErrWebhookKeyExists = errors.New("webhook key already exists")

// CreateWebhookKey generates a new project-scoped webhook key, stores its
// SHA-256 hash, and returns the raw key (shown once) along with the record.
func (d *DB) CreateWebhookKey(ctx context.Context, projectID uint64, name string) (string, WebhookKeyRecord, error) {
	if projectID == 0 {
		return "", WebhookKeyRecord{}, fmt.Errorf("webhook key requires a project")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", WebhookKeyRecord{}, fmt.Errorf("webhook key name is empty")
	}
	raw, err := auth.NewWebhookKeyValue()
	if err != nil {
		return "", WebhookKeyRecord{}, err
	}
	rec := WebhookKeyRecord{
		ProjectID: projectID,
		Name:      name,
		KeyHash:   auth.TokenKey(raw),
		Prefix:    raw[:len(auth.WebhookKeyPrefix)+8],
		CreatedAt: time.Now().UTC(),
	}
	if err := d.gdb.WithContext(ctx).Create(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return "", WebhookKeyRecord{}, fmt.Errorf("%w: %q", ErrWebhookKeyExists, name)
		}
		return "", WebhookKeyRecord{}, fmt.Errorf("insert webhook key: %w", err)
	}
	return raw, rec, nil
}

// ListWebhookKeys returns all webhook keys for a project, ordered by name.
func (d *DB) ListWebhookKeys(ctx context.Context, projectID uint64) ([]WebhookKeyRecord, error) {
	return listByProject[WebhookKeyRecord](d.gdb.WithContext(ctx), projectID, "name")
}

// DeleteWebhookKey removes a webhook key by project and name.
func (d *DB) DeleteWebhookKey(ctx context.Context, projectID uint64, name string) error {
	return deleteWhere[WebhookKeyRecord](d.gdb.WithContext(ctx), ErrNotFound, "project_id = ? AND name = ?", projectID, name)
}

// LookupWebhookKey verifies a raw webhook key against projectID and updates
// its last_used_at timestamp on match.
func (d *DB) LookupWebhookKey(ctx context.Context, projectID uint64, raw string) (WebhookKeyRecord, error) {
	rec, err := firstWhere[WebhookKeyRecord](
		d.gdb.WithContext(ctx), ErrNotFound,
		"project_id = ? AND key_hash = ?", projectID, auth.TokenKey(raw),
	)
	if err != nil {
		return WebhookKeyRecord{}, err
	}
	now := time.Now().UTC()
	if err := d.gdb.WithContext(ctx).Model(&rec).Update("last_used_at", now).Error; err != nil {
		return WebhookKeyRecord{}, err
	}
	rec.LastUsedAt = &now
	return rec, nil
}
