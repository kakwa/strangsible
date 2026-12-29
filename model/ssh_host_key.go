package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/config"
	"golang.org/x/crypto/ssh"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Host key statuses in host_keys: pending and rejected both await an operator
// decision; "rejected" marks a key that replaced a previously approved one.
const (
	HostKeyApproved = "approved"
	HostKeyPending  = "pending"
	HostKeyRejected = "rejected"
)

// ErrNoPendingHostKey reports an approval or rejection of a host with no
// outstanding trust decision.
var ErrNoPendingHostKey = errors.New("no pending host key")

// ErrHostKeyFingerprintMismatch reports an approval whose fingerprint guard
// does not match the pending key.
var ErrHostKeyFingerprintMismatch = errors.New("host key fingerprint mismatch")

// HostKeyRecord is one SSH host key trusted (or awaiting trust) for a project:
// at most one row per project and host; a changed key replaces the old record.
type HostKeyRecord struct {
	ID          uint64  `gorm:"primaryKey"`
	ProjectID   uint64  `gorm:"not null;index;uniqueIndex:idx_host_keys_project_host,priority:1"`
	Project     Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Host        string  `gorm:"size:255;not null;uniqueIndex:idx_host_keys_project_host,priority:2"`
	Fingerprint string  `gorm:"size:255;not null"`
	PublicKey   string  `gorm:"type:text;not null"`
	Status      string  `gorm:"size:16;not null"`
	FirstSeen   time.Time
}

// TableName pins the table name; gorm's default for HostKeyRecord would be
// host_key_records.
func (HostKeyRecord) TableName() string { return "host_keys" }

// ListHostKeys returns every host key of one project, in host order.
func (d *DB) ListHostKeys(ctx context.Context, projectID uint64) ([]HostKeyRecord, error) {
	var keys []HostKeyRecord
	err := d.gdb.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("host").
		Find(&keys).Error
	return keys, err
}

// SaveHostKey inserts or replaces the record of one host in a project; the
// (project_id, host) conflict key makes a changed key supersede the old one.
func (d *DB) SaveHostKey(ctx context.Context, key HostKeyRecord) error {
	if key.ProjectID == 0 || key.Host == "" {
		return errors.New("host key requires a project and a host")
	}
	if key.FirstSeen.IsZero() {
		key.FirstSeen = time.Now().UTC()
	}
	err := d.gdb.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "project_id"}, {Name: "host"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"fingerprint", "public_key", "status", "first_seen",
		}),
	}).Create(&key).Error
	if err != nil {
		return fmt.Errorf("save host key %q: %w", key.Host, err)
	}
	return nil
}

// ApproveHostKey moves an outstanding key of one host to approved. An empty
// fingerprint skips the guard; a non-empty one must match exactly.
func (d *DB) ApproveHostKey(ctx context.Context, projectID uint64, host, fingerprint string) error {
	var key HostKeyRecord
	err := d.gdb.WithContext(ctx).
		Where("project_id = ? AND host = ? AND status <> ?", projectID, host, HostKeyApproved).
		First(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNoPendingHostKey
	}
	if err != nil {
		return err
	}
	if fingerprint != "" && key.Fingerprint != fingerprint {
		return ErrHostKeyFingerprintMismatch
	}
	// The status guard keeps a concurrent approval from being overwritten.
	res := d.gdb.WithContext(ctx).Model(&HostKeyRecord{}).
		Where("id = ? AND status <> ?", key.ID, HostKeyApproved).
		Update("status", HostKeyApproved)
	if res.Error != nil {
		return fmt.Errorf("approve host key %q: %w", host, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNoPendingHostKey
	}
	return nil
}

// RejectHostKey removes an outstanding key of one host. Approved keys are
// never removed here: an operator cannot reject a key already trusted.
func (d *DB) RejectHostKey(ctx context.Context, projectID uint64, host string) error {
	res := d.gdb.WithContext(ctx).
		Where("project_id = ? AND host = ? AND status <> ?", projectID, host, HostKeyApproved).
		Delete(&HostKeyRecord{})
	if res.Error != nil {
		return fmt.Errorf("reject host key %q: %w", host, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNoPendingHostKey
	}
	return nil
}

// syncGitHostKeys stores the git server keys declared trusted in project.yml
// as approved, like syncSSHKeys; API decisions for other hosts are untouched.
func (d *DB) syncGitHostKeys(tx *gorm.DB, projectID uint64, keys []cfg.GitHostKeySpec) error {
	for _, key := range keys {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey))
		if err != nil {
			return fmt.Errorf("sync git host key %q: %w", key.Host, err)
		}
		record := HostKeyRecord{
			ProjectID:   projectID,
			Host:        key.Host,
			Fingerprint: ssh.FingerprintSHA256(pub),
			PublicKey:   string(ssh.MarshalAuthorizedKey(pub)),
			Status:      HostKeyApproved,
			FirstSeen:   time.Now().UTC(),
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "project_id"}, {Name: "host"}},
			DoUpdates: clause.AssignmentColumns([]string{"fingerprint", "public_key", "status"}),
		}).Create(&record).Error; err != nil {
			return fmt.Errorf("sync git host key %q: %w", key.Host, err)
		}
	}
	return nil
}
