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
// ones, the oldest being evicted first. Rotation history lives inline in the record.
const MaxSecretValues = 10

// SecretRecord is one named secret stored per project; its templated fields
// reference values as {{ .Secrets.<name> }}, resolved at config load.
type SecretRecord struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_secrets_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_secrets_project_name,priority:2"`
	// Settings is free-form JSON stored as jsonb; the store never interprets it.
	Settings []byte `gorm:"type:jsonb"`
	// Value holds the encrypted JSON array of the secret's values, oldest
	// first; the last entry is current.
	Value string `gorm:"type:text;not null"`
	// Values is the decrypted value list, filled by the read paths; not a column.
	Values     []string `gorm:"-"`
	FromConfig bool     `gorm:"not null;default:false"`
	// CreatedAt and UpdatedAt track when the secret was first stored and last updated.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TableName pins the table name; gorm's default for SecretRecord would be
// secret_records.
func (SecretRecord) TableName() string { return "secrets" }

// ErrSecretExists reports a secret-name conflict within one project.
var ErrSecretExists = errors.New("secret already exists")

// ListSecrets returns the secrets stored for one project, in name order,
// with each secret's value list decrypted into Values.
func (d *DB) ListSecrets(ctx context.Context, projectID uint64) ([]SecretRecord, error) {
	secrets, err := listByProject[SecretRecord](d.gdb.WithContext(ctx), projectID, "name")
	if err != nil {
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

// Secret returns one secret by name from a project, value list decrypted into
// Values; ErrNotFound when the project has no secret of that name.
func (d *DB) Secret(ctx context.Context, projectID uint64, name string) (SecretRecord, error) {
	secret, err := firstWhere[SecretRecord](d.gdb.WithContext(ctx),
		fmt.Errorf("secret %q: %w", name, ErrNotFound), "project_id = ? AND name = ?", projectID, name)
	if err != nil {
		return SecretRecord{}, err
	}
	values, err := d.decodeValues(secret.Value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	secret.Values = values
	return secret, nil
}

// AddSecret stores a new secret for a project; ErrSecretExists on name conflict.
// Needs at least one value; only the most recent MaxSecretValues are kept.
func (d *DB) AddSecret(ctx context.Context, secret SecretRecord) error {
	if secret.ProjectID == 0 {
		return errors.New("secret requires a project")
	}
	if len(secret.Values) == 0 {
		return fmt.Errorf("secret %q: requires at least one value", secret.Name)
	}
	stored, values, err := d.encodeValues(secret.Name, secret.Values)
	if err != nil {
		return err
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

// UpdateSecret rotates a secret: new values are appended unless already
// current; the list is bounded to MaxSecretValues entries.
func (d *DB) UpdateSecret(ctx context.Context, projectID uint64, name string, settings []byte, values []string) (SecretRecord, error) {
	if len(values) == 0 {
		return SecretRecord{}, errors.New("secret requires a value")
	}
	secret, err := d.Secret(ctx, projectID, name)
	if err != nil {
		return SecretRecord{}, err
	}
	if secret.FromConfig {
		return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrManagedByConfig)
	}
	// Append the new values, skipping one equal to the current last.
	merged := secret.Values
	for _, v := range values {
		if len(merged) > 0 && merged[len(merged)-1] == v {
			continue
		}
		merged = append(merged, v)
	}
	stored, merged, err := d.encodeValues(name, merged)
	if err != nil {
		return SecretRecord{}, err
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

// DeleteSecret removes one secret by name from a project with its whole value
// history; ErrNotFound when the project has no secret of that name, or
// ErrManagedByConfig when the secret comes from a configuration file.
func (d *DB) DeleteSecret(ctx context.Context, projectID uint64, name string) error {
	secret, err := firstWhere[SecretRecord](d.gdb.WithContext(ctx),
		fmt.Errorf("secret %q: %w", name, ErrNotFound), "project_id = ? AND name = ?", projectID, name)
	if err != nil {
		return err
	}
	if secret.FromConfig {
		return fmt.Errorf("secret %q: %w", name, ErrManagedByConfig)
	}
	if err := deleteWhere[SecretRecord](d.gdb.WithContext(ctx),
		fmt.Errorf("secret %q: %w", name, ErrNotFound), "project_id = ? AND name = ?", projectID, name); err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("delete secret %q: %w", name, err)
	}
	return nil
}

// encodeValues trims the value list to MaxSecretValues, marshals it, and
// encrypts it for at-rest storage, returning the stored blob and trimmed list.
func (d *DB) encodeValues(name string, values []string) (string, []string, error) {
	if len(values) > MaxSecretValues {
		values = values[len(values)-MaxSecretValues:]
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", nil, fmt.Errorf("encode secret %q: %w", name, err)
	}
	stored, err := d.encValue(string(encoded))
	if err != nil {
		return "", nil, fmt.Errorf("encrypt secret %q: %w", name, err)
	}
	return stored, values, nil
}

// decodeValues decrypts the stored blob and parses the value list. A blob that
// is not a JSON array is one value: pre-list records hold one plaintext value.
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
