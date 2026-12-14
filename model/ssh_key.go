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

// SSHKeyRecord is one private key stored in the database, scoped to a
// project. Workers offer these keys when they dial hosts over the
// Go-managed SSH transport, so key material never has to live on disk.
type SSHKeyRecord struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_ssh_keys_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_ssh_keys_project_name,priority:2"`
	// PrivateKey holds the full PEM-encoded private key.
	PrivateKey string `gorm:"type:text;not null"`
	// Passphrase decrypts PrivateKey when it is passphrase-protected.
	Passphrase string `gorm:"size:512"`
	CreatedAt  time.Time
}

// TableName pins the table name; gorm's default for SSHKeyRecord would be
// ssh_key_records.
func (SSHKeyRecord) TableName() string { return "ssh_keys" }

// ErrSSHKeyExists reports a key-name conflict within one project.
var ErrSSHKeyExists = errors.New("ssh key already exists")

// ProjectID resolves a project name to the ID of its row. An unknown
// name is ErrNotFound.
func (d *DB) ProjectID(ctx context.Context, name string) (uint64, error) {
	var project Project
	err := d.gdb.WithContext(ctx).Where("name = ?", name).First(&project).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, fmt.Errorf("project %q: %w", name, ErrNotFound)
		}
		return 0, err
	}
	return project.ID, nil
}

// ListSSHKeys returns the keys stored for one project, in name order, with
// the private key material and passphrases decrypted.
func (d *DB) ListSSHKeys(ctx context.Context, projectID uint64) ([]SSHKeyRecord, error) {
	var keys []SSHKeyRecord
	if err := d.gdb.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("name").
		Find(&keys).Error; err != nil {
		return nil, err
	}
	for i := range keys {
		pk, err := d.decValue(keys[i].PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("decrypt ssh key %q: %w", keys[i].Name, err)
		}
		keys[i].PrivateKey = pk
		pp, err := d.decValue(keys[i].Passphrase)
		if err != nil {
			return nil, fmt.Errorf("decrypt ssh key %q: %w", keys[i].Name, err)
		}
		keys[i].Passphrase = pp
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
	// Encrypt the key material before it touches the database.
	pk, err := d.encValue(key.PrivateKey)
	if err != nil {
		return fmt.Errorf("encrypt ssh key %q: %w", key.Name, err)
	}
	key.PrivateKey = pk
	pp, err := d.encValue(key.Passphrase)
	if err != nil {
		return fmt.Errorf("encrypt ssh key %q: %w", key.Name, err)
	}
	key.Passphrase = pp
	if err := d.gdb.WithContext(ctx).Create(&key).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return fmt.Errorf("ssh key %q: %w", key.Name, ErrSSHKeyExists)
		}
		return fmt.Errorf("insert ssh key %q: %w", key.Name, err)
	}
	return nil
}

// syncSSHKeys upserts the private keys declared in project.yml. Keys added
// through the API are left alone, so operators can still manage keys without
// editing the file. The file is authoritative for the keys it does declare:
// changing a key's material in YAML overwrites the stored value at startup.
func (d *DB) syncSSHKeys(tx *gorm.DB, projectID uint64, keys []cfg.SSHKeySpec) error {
	for _, key := range keys {
		// Encrypt the key material before it touches the database.
		pk, err := d.encValue(key.PrivateKey)
		if err != nil {
			return fmt.Errorf("sync ssh key %q: %w", key.Name, err)
		}
		pp, err := d.encValue(key.Passphrase)
		if err != nil {
			return fmt.Errorf("sync ssh key %q: %w", key.Name, err)
		}
		record := SSHKeyRecord{
			ProjectID:  projectID,
			Name:       key.Name,
			PrivateKey: pk,
			Passphrase: pp,
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "project_id"}, {Name: "name"}},
			DoUpdates: clause.AssignmentColumns([]string{"private_key", "passphrase"}),
		}).Create(&record).Error; err != nil {
			return fmt.Errorf("sync ssh key %q: %w", key.Name, err)
		}
	}
	return nil
}

// DeleteSSHKey removes one key by name from a project. It returns
// ErrNotFound when the project has no key of that name.
func (d *DB) DeleteSSHKey(ctx context.Context, projectID uint64, name string) error {
	res := d.gdb.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, name).
		Delete(&SSHKeyRecord{})
	if res.Error != nil {
		return fmt.Errorf("delete ssh key %q: %w", name, res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("ssh key %q: %w", name, ErrNotFound)
	}
	return nil
}
