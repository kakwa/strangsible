package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// MaxSecretValues bounds how many values a secret keeps: the most recent
// ones, the oldest being evicted first. Every value in the list — current
// and past — is masked in run output, so a secret's rotation history can
// live inline in the record instead of a companion.
const MaxSecretValues = 10

// SecretRecord is one named secret document stored in the database, scoped to
// a project. Playbooks declare the names they need in .strangsible.yml; the worker
// resolves the values at run time and injects them under the strangsible_secrets
// variable, so secret material never has to live on the project checkout's
// disk.
type SecretRecord struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_secrets_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_secrets_project_name,priority:2"`
	// Settings is free-form JSON configuration supplied with the secret and
	// stored as jsonb. The store never interprets it; it exists for callers
	// that want to keep their own metadata next to the secret.
	Settings []byte `gorm:"type:jsonb"`
	// Value holds the encrypted JSON array of the secret's values, oldest
	// first; the last entry is the current value. The whole blob is encrypted
	// at rest, so past values stay available for masking without a companion
	// record.
	Value string `gorm:"type:text;not null"`
	// Values is the decrypted value list. The read paths fill it; it is not a
	// column.
	Values []string `gorm:"-"`
	// CreatedAt and UpdatedAt track when the secret was first stored and
	// last updated.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TableName pins the table name; gorm's default for SecretRecord would be
// secret_records.
func (SecretRecord) TableName() string { return "secrets" }

// ErrSecretExists reports a secret-name conflict within one project.
var ErrSecretExists = errors.New("secret already exists")

// encodeValues marshals the value list and encrypts it for at-rest storage.
func (d *DB) encodeValues(values []string) (string, error) {
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return d.encValue(string(encoded))
}

// decodeValues decrypts the stored blob and parses the value list. A blob
// that does not parse as a JSON array is treated as a single value: records
// stored before values became a list hold one plaintext value.
func (d *DB) decodeValues(stored string) ([]string, error) {
	raw, err := d.decValue(stored)
	if err != nil {
		return nil, err
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return []string{raw}, nil
	}
	return values, nil
}

// trimSecretValues keeps the most recent MaxSecretValues entries of a value
// list, evicting the oldest first.
func trimSecretValues(values []string) []string {
	if len(values) <= MaxSecretValues {
		return values
	}
	return values[len(values)-MaxSecretValues:]
}

// ListSecrets returns the secrets stored for one project, in name order,
// with each secret's value list decrypted into Values.
func (d *DB) ListSecrets(ctx context.Context, projectID uint64) ([]SecretRecord, error) {
	var secrets []SecretRecord
	if err := d.gdb.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("name").
		Find(&secrets).Error; err != nil {
		return nil, err
	}
	for i := range secrets {
		values, err := d.decodeValues(secrets[i].Value)
		if err != nil {
			return nil, fmt.Errorf("decrypt secret %q: %w", secrets[i].Name, err)
		}
		secrets[i].Values = values
	}
	return secrets, nil
}

// Secret returns one secret by name from a project, with its value list
// decrypted into Values. It returns ErrNotFound when the project has no
// secret of that name.
func (d *DB) Secret(ctx context.Context, projectID uint64, name string) (SecretRecord, error) {
	var secret SecretRecord
	err := d.gdb.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, name).
		First(&secret).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrNotFound)
		}
		return SecretRecord{}, err
	}
	values, err := d.decodeValues(secret.Value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	secret.Values = values
	return secret, nil
}

// AddSecret stores a new secret for a project. It fails with ErrSecretExists
// when the project already has a secret of that name. The value list must
// hold at least one value; only the most recent MaxSecretValues entries are
// kept.
func (d *DB) AddSecret(ctx context.Context, secret SecretRecord) error {
	if secret.ProjectID == 0 {
		return errors.New("secret requires a project")
	}
	if len(secret.Values) == 0 {
		return fmt.Errorf("secret %q: requires at least one value", secret.Name)
	}
	values := trimSecretValues(secret.Values)
	stored, err := d.encodeValues(values)
	if err != nil {
		return fmt.Errorf("encrypt secret %q: %w", secret.Name, err)
	}
	secret.Value = stored
	secret.Values = values
	if err := d.gdb.WithContext(ctx).Create(&secret).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return fmt.Errorf("secret %q: %w", secret.Name, ErrSecretExists)
		}
		return fmt.Errorf("insert secret %q: %w", secret.Name, err)
	}
	return nil
}

// UpdateSecret rotates a secret: the new values are appended to the secret's
// value list, so the values it loses stay in the list and keep being masked
// in run output. A value already current is not appended again, so repeating
// a rotation does not grow the history. Only the most recent
// MaxSecretValues entries are kept, the oldest being evicted first. Settings,
// when non-nil, replaces the secret's settings; nil leaves them untouched.
// It returns ErrNotFound when the project has no secret of that name.
func (d *DB) UpdateSecret(ctx context.Context, projectID uint64, name string, settings []byte, values []string) (SecretRecord, error) {
	if len(values) == 0 {
		return SecretRecord{}, errors.New("secret requires a value")
	}
	var secret SecretRecord
	if err := d.gdb.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, name).
		First(&secret).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrNotFound)
		}
		return SecretRecord{}, err
	}
	current, err := d.decodeValues(secret.Value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	merged := current
	for _, v := range values {
		if len(merged) > 0 && merged[len(merged)-1] == v {
			continue
		}
		merged = append(merged, v)
	}
	merged = trimSecretValues(merged)
	stored, err := d.encodeValues(merged)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("encrypt secret %q: %w", name, err)
	}
	if settings != nil {
		secret.Settings = settings
	}
	secret.Value = stored
	secret.Values = merged
	if err := d.gdb.WithContext(ctx).Save(&secret).Error; err != nil {
		return SecretRecord{}, fmt.Errorf("update secret %q: %w", name, err)
	}
	return secret, nil
}

// DeleteSecret removes one secret by name from a project, together with its
// whole value history. It returns ErrNotFound when the project has no secret
// of that name.
func (d *DB) DeleteSecret(ctx context.Context, projectID uint64, name string) error {
	res := d.gdb.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, name).
		Delete(&SecretRecord{})
	if res.Error != nil {
		return fmt.Errorf("delete secret %q: %w", name, res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("secret %q: %w", name, ErrNotFound)
	}
	return nil
}