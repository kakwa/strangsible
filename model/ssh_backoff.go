package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// SSHBackoffRecord tracks consecutive SSH connection failures for one
// (project, playbook) pair so all servers sharing a database observe the same
// scheduled-run backoff window.
type SSHBackoffRecord struct {
	ID           uint64    `gorm:"primaryKey"`
	Project      string    `gorm:"size:255;uniqueIndex:idx_ssh_backoff_pair;not null"`
	Playbook     string    `gorm:"size:512;uniqueIndex:idx_ssh_backoff_pair;not null"`
	Failures     int       `gorm:"not null"`
	BackoffUntil time.Time `gorm:"not null"`
	UpdatedAt    time.Time `gorm:"not null"`
}

// TableName pins the table name; gorm's default for SSHBackoffRecord would be
// ssh_backoff_records.
func (SSHBackoffRecord) TableName() string { return "ssh_backoffs" }

// SSHBackoffStore persists per-(project, playbook) SSH failure backoff state
// in the ssh_backoffs table. It satisfies queue.BackoffStore.
type SSHBackoffStore struct {
	db *gorm.DB
}

// SSHBackoffs returns the SSH backoff store backed by this database.
func (d *DB) SSHBackoffs() *SSHBackoffStore {
	return &SSHBackoffStore{db: d.gdb}
}

// Allowed reports whether scheduled runs for (project, playbook) may proceed at now.
func (s *SSHBackoffStore) Allowed(ctx context.Context, project, playbook string, now time.Time) (bool, error) {
	var rec SSHBackoffRecord
	err := s.db.WithContext(ctx).
		Where("project = ? AND playbook = ?", project, playbook).
		First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return !now.Before(rec.BackoffUntil), nil
}

// RecordFailure increments the consecutive SSH failure count for (project, playbook)
// and advances backoff_until by delayFn(failures).
func (s *SSHBackoffStore) RecordFailure(ctx context.Context, project, playbook string, now time.Time, delayFn func(int) time.Duration) (int, time.Duration, error) {
	var (
		count int
		delay time.Duration
	)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rec SSHBackoffRecord
		err := tx.Where("project = ? AND playbook = ?", project, playbook).First(&rec).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			count = 1
			delay = delayFn(count)
			rec = SSHBackoffRecord{
				Project:      project,
				Playbook:     playbook,
				Failures:     count,
				BackoffUntil: now.Add(delay).UTC(),
				UpdatedAt:    now.UTC(),
			}
			return tx.Create(&rec).Error
		case err != nil:
			return err
		default:
			count = rec.Failures + 1
			delay = delayFn(count)
			rec.Failures = count
			rec.BackoffUntil = now.Add(delay).UTC()
			rec.UpdatedAt = now.UTC()
			return tx.Save(&rec).Error
		}
	})
	return count, delay, err
}

// Clear removes any active backoff for (project, playbook), reporting whether
// one existed.
func (s *SSHBackoffStore) Clear(ctx context.Context, project, playbook string) (bool, error) {
	res := s.db.WithContext(ctx).
		Where("project = ? AND playbook = ?", project, playbook).
		Delete(&SSHBackoffRecord{})
	return res.RowsAffected > 0, res.Error
}
