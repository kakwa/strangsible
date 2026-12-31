package store

import (
	"context"
	"fmt"
	"time"
)

// WebhookEventRecord records one git sync webhook invocation for a project.
type WebhookEventRecord struct {
	ID          uint64    `gorm:"primaryKey" json:"id"`
	ProjectID   uint64    `gorm:"not null;index" json:"-"`
	Project     Project   `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;" json:"-"`
	Branch      string    `gorm:"size:255" json:"branch,omitempty"`
	Rev         string    `gorm:"size:255" json:"rev,omitempty"`
	Changed     bool      `gorm:"not null;default:false" json:"changed"`
	Status      string    `gorm:"size:32;not null" json:"status"`
	Error       string    `gorm:"type:text" json:"error,omitempty"`
	TriggeredBy string    `gorm:"size:255" json:"triggered_by,omitempty"`
	CreatedAt   time.Time `gorm:"index" json:"created_at"`
}

// TableName pins the table name to webhook_events.
func (WebhookEventRecord) TableName() string { return "webhook_events" }

// RecordWebhookEvent inserts one webhook event row.
func (d *DB) RecordWebhookEvent(ctx context.Context, ev WebhookEventRecord) error {
	if ev.ProjectID == 0 {
		return fmt.Errorf("webhook event requires a project")
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	if err := d.gdb.WithContext(ctx).Create(&ev).Error; err != nil {
		return fmt.Errorf("insert webhook event: %w", err)
	}
	return nil
}

// ListWebhookEvents returns the most recent webhook events for a project,
// ordered newest first.
func (d *DB) ListWebhookEvents(ctx context.Context, projectID uint64, limit int) ([]WebhookEventRecord, error) {
	q := d.gdb.WithContext(ctx).Where("project_id = ?", projectID).Order("created_at DESC, id DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	out := []WebhookEventRecord{}
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}
