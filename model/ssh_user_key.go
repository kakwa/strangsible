package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/config"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SSHKeyRecord is one private key stored per project. Workers offer these keys
// over the Go-managed SSH transport; key material never has to live on disk.
type SSHKeyRecord struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_ssh_keys_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_ssh_keys_project_name,priority:2"`
	// PrivateKey holds the full PEM-encoded private key.
	PrivateKey string `gorm:"type:text;not null"`
	// Passphrase decrypts PrivateKey when it is passphrase-protected.
	Passphrase string `gorm:"size:512"`
	FromConfig bool   `gorm:"not null;default:false"`
	CreatedAt  time.Time
}

// TableName pins the table name; gorm's default for SSHKeyRecord would be
// ssh_key_records.
func (SSHKeyRecord) TableName() string { return "ssh_keys" }

// ErrSSHKeyExists reports a key-name conflict within one project.
var ErrSSHKeyExists = errors.New("ssh key already exists")

// cryptSSHKey transforms a key record's sensitive fields in place via fn.
func cryptSSHKey(fn func(string) (string, error), key *SSHKeyRecord, verb string) error {
	pk, err := fn(key.PrivateKey)
	if err != nil {
		return fmt.Errorf("%s ssh key %q: %w", verb, key.Name, err)
	}
	pp, err := fn(key.Passphrase)
	if err != nil {
		return fmt.Errorf("%s ssh key %q: %w", verb, key.Name, err)
	}
	key.PrivateKey, key.Passphrase = pk, pp
	return nil
}

// ListSSHKeys returns the keys stored for one project, in name order, with
// the private key material and passphrases decrypted.
func (d *DB) ListSSHKeys(ctx context.Context, projectID uint64) ([]SSHKeyRecord, error) {
	keys, err := listByProject[SSHKeyRecord](d.gdb.WithContext(ctx), projectID, "name")
	if err != nil {
		return nil, err
	}
	for i := range keys {
		if err := cryptSSHKey(d.decValue, &keys[i], "decrypt"); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// AddSSHKey stores a new key for a project. It fails with
// ErrSSHKeyExists when the project already has a key of that name.
func (d *DB) AddSSHKey(ctx context.Context, key SSHKeyRecord) error {
	if key.ProjectID == 0 {
		return errors.New("ssh key requires a project")
	}
	if key.PrivateKey == "" {
		return errors.New("ssh key requires private key material")
	}
	if err := cryptSSHKey(d.encValue, &key, "encrypt"); err != nil {
		return err
	}
	if err := d.gdb.WithContext(ctx).Create(&key).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return fmt.Errorf("ssh key %q: %w", key.Name, ErrSSHKeyExists)
		}
		return fmt.Errorf("insert ssh key %q: %w", key.Name, err)
	}
	return nil
}

// syncSSHKeys upserts the private keys declared in project.yml; API-added keys
// are left alone, but the file overwrites stored material for keys it declares.
func (d *DB) syncSSHKeys(tx *gorm.DB, projectID uint64, keys []cfg.SSHKeySpec) error {
	for _, key := range keys {
		record := SSHKeyRecord{
			ProjectID:  projectID,
			Name:       key.Name,
			PrivateKey: key.PrivateKey,
			Passphrase: key.Passphrase,
			FromConfig: true,
		}
		if err := cryptSSHKey(d.encValue, &record, "sync"); err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "project_id"}, {Name: "name"}},
			DoUpdates: clause.AssignmentColumns([]string{"private_key", "passphrase", "from_config"}),
		}).Create(&record).Error; err != nil {
			return fmt.Errorf("sync ssh key %q: %w", key.Name, err)
		}
	}
	return nil
}

// DeleteSSHKey removes one key by name from a project. It returns
// ErrNotFound when the project has no key of that name, or ErrManagedByConfig
// when the key comes from a configuration file.
func (d *DB) DeleteSSHKey(ctx context.Context, projectID uint64, name string) error {
	key, err := firstWhere[SSHKeyRecord](d.gdb.WithContext(ctx),
		fmt.Errorf("ssh key %q: %w", name, ErrNotFound), "project_id = ? AND name = ?", projectID, name)
	if err != nil {
		return err
	}
	if key.FromConfig {
		return fmt.Errorf("ssh key %q: %w", name, ErrManagedByConfig)
	}
	if err := deleteWhere[SSHKeyRecord](d.gdb.WithContext(ctx),
		fmt.Errorf("ssh key %q: %w", name, ErrNotFound), "project_id = ? AND name = ?", projectID, name); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("delete ssh key %q: %w", name, err)
	}
	return nil
}
