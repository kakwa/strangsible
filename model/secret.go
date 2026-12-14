package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// SecretRecord is one named secret document stored in the database, scoped to
// a project. Playbooks declare the names they need in .strangsible.yml; the worker
// resolves the values at run time and injects them under the strangsible_secrets
// variable, so secret material never has to live on the project checkout's
// disk.
// Secret types select where a secret's value lives. Internal secrets keep
// their value in the database; vault secrets keep only the name and the KV
// path in the database, and the value is read at run time from the
// configured Vault (or OpenBao) KV v2 mount. Vault is externally managed:
// strangsible only reads from it.
const (
	SecretTypeInternal = "internal"
	SecretTypeVault    = "vault"
)

type SecretRecord struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_secrets_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_secrets_project_name,priority:2"`
	// Type selects where the value lives (see the type constants above).
	// Defaults to internal for rows stored before the column existed.
	Type string `gorm:"size:16;not null;default:internal"`
	// Path is the KV v2 path, relative to the configured KV mount, where a
	// vault-type secret's value lives. Empty for internal secrets.
	Path string `gorm:"size:255"`
	// Value holds the secret document as authored. It is JSON-like; the
	// worker parses valid JSON into a structured variable and otherwise
	// exposes it as a string. Empty for vault-type secrets, whose values
	// live in Vault.
	Value string `gorm:"type:text;not null"`
	// CreatedAt and UpdatedAt track when the secret was first stored and
	// last rotated.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TableName pins the table name; gorm's default for SecretRecord would be
// secret_records.
func (SecretRecord) TableName() string { return "secrets" }

// ErrSecretExists reports a secret-name conflict within one project.
var ErrSecretExists = errors.New("secret already exists")

// ErrReservedSecretName reports a secret name that is reserved for the store's
// companion records (rotation settings, version metadata, old-value history)
// and cannot be managed directly.
var ErrReservedSecretName = errors.New("secret name is reserved")

// OldValuesPrefix is the reserved name prefix of the companion record that
// holds a secret's previous values, so a rotated secret's old values can still
// be masked out of run output. The companion of a secret named "db_password"
// is stored under "__old_values__db_password".
const OldValuesPrefix = "__old_values__"

// MaxOldValues bounds the old-value history of a manually managed secret (one
// with no rotation setting): only the most recent values are kept, the oldest
// being evicted first. Versioned secrets bound their history by
// rotation.coexisting instead.
const MaxOldValues = 10

// OldValuesName returns the companion record name that holds the old values of
// the secret named key.
func OldValuesName(key string) string { return OldValuesPrefix + key }

// IsReservedName reports whether name is reserved for any of the store's
// companion records. Companions are store internals: they are never listed,
// readable, manageable or deletable as secrets, so the API rejects them
// before any lookup.
func IsReservedName(name string) bool { return reservedName(name) }

// reservedName reports whether name is reserved for any of the store's
// companion records. Setting and metadata prefixes are declared in
// secret_versions.go.
func reservedName(name string) bool {
	return strings.HasPrefix(name, OldValuesPrefix) ||
		strings.HasPrefix(name, SettingPrefix) ||
		strings.HasPrefix(name, MetadataPrefix)
}

// companionNames returns every reserved companion name that belongs to the
// secret named key. Deleting the secret removes all of them.
func companionNames(key string) []string {
	return []string{SettingName(key), MetadataName(key), OldValuesName(key)}
}

// pushOldValue returns the new history of a rotated secret: oldValue appended
// to the existing history (a JSON array of the previous values, or empty or
// invalid), keeping only the most recent MaxOldValues entries.
func pushOldValue(history, oldValue string) string {
	values := []string{}
	if err := json.Unmarshal([]byte(history), &values); err != nil || values == nil {
		values = []string{}
	}
	values = append(values, oldValue)
	if len(values) > MaxOldValues {
		values = values[len(values)-MaxOldValues:]
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return oldValue
	}
	return string(encoded)
}

// ListSecrets returns the secrets stored for one project, in name order.
// Old-value history companions are store internals: they are read only to mask
// rotated values out of run output, so they are not listed.
func (d *DB) ListSecrets(ctx context.Context, projectID uint64) ([]SecretRecord, error) {
	var secrets []SecretRecord
	if err := d.gdb.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("name").
		Find(&secrets).Error; err != nil {
		return nil, err
	}
	out := make([]SecretRecord, 0, len(secrets))
	for i := range secrets {
		if reservedName(secrets[i].Name) {
			continue
		}
		v, err := d.decValue(secrets[i].Value)
		if err != nil {
			return nil, fmt.Errorf("decrypt secret %q: %w", secrets[i].Name, err)
		}
		secrets[i].Value = v
		out = append(out, secrets[i])
	}
	return out, nil
}

// Secret returns one secret by name from a project. It returns ErrNotFound
// when the project has no secret of that name.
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
	v, err := d.decValue(secret.Value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	secret.Value = v
	return secret, nil
}

// validateSecretRecord checks the invariants of a secret record. An internal
// secret carries its value in the database; a vault secret carries only the
// KV path of the value, which must be non-empty, and no value. An empty type
// normalizes to internal; any other type is an error.
func validateSecretRecord(secret *SecretRecord) error {
	if secret.Type == "" {
		secret.Type = SecretTypeInternal
	}
	switch secret.Type {
	case SecretTypeInternal:
		if secret.Value == "" {
			return errors.New("secret requires a value")
		}
	case SecretTypeVault:
		if secret.Path == "" {
			return errors.New("vault secret requires a KV path")
		}
		if secret.Value != "" {
			return errors.New("vault secret must not store a value")
		}
	default:
		return fmt.Errorf("unknown secret type %q", secret.Type)
	}
	return nil
}

// AddSecret stores a new secret for a project. It fails with ErrSecretExists
// when the project already has a secret of that name, and with
// ErrReservedSecretName when the name is reserved for old-value history. An
// empty type is treated as internal.
func (d *DB) AddSecret(ctx context.Context, secret SecretRecord) error {
	if secret.ProjectID == 0 {
		return errors.New("secret requires a project")
	}
	if err := validateSecretRecord(&secret); err != nil {
		return fmt.Errorf("secret %q: %w", secret.Name, err)
	}
	if reservedName(secret.Name) {
		return fmt.Errorf("secret %q: %w", secret.Name, ErrReservedSecretName)
	}
	// Encrypt the value before it touches the database; an empty value
	// (vault-type secrets) is left untouched.
	stored, err := d.encValue(secret.Value)
	if err != nil {
		return fmt.Errorf("encrypt secret %q: %w", secret.Name, err)
	}
	secret.Value = stored
	if err := d.gdb.WithContext(ctx).Create(&secret).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return fmt.Errorf("secret %q: %w", secret.Name, ErrSecretExists)
		}
		return fmt.Errorf("insert secret %q: %w", secret.Name, err)
	}
	return nil
}

// ErrVaultSecretManagedExternally reports an attempt to change the value of a
// vault-type secret through the store. Vault secrets are externally managed:
// strangsible only reads their values from Vault, so only their path can change.
var ErrVaultSecretManagedExternally = errors.New("vault secret is managed in Vault; only its path can be changed")

// UpdateSecret replaces the value of an existing internal secret. When the
// value actually changes, the previous value is pushed onto the secret's
// __old_values__ companion (see MaxOldValues), so the old value can still be
// masked out of run output after a rotation. It returns ErrNotFound when the
// project has no secret of that name, ErrReservedSecretName when the name
// belongs to the history the store manages itself, and
// ErrVaultSecretManagedExternally when the secret is vault-type.
func (d *DB) UpdateSecret(ctx context.Context, projectID uint64, name, value string) (SecretRecord, error) {
	if value == "" {
		return SecretRecord{}, errors.New("secret requires a value")
	}
	if reservedName(name) {
		return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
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
	if secret.Type == SecretTypeVault {
		return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrVaultSecretManagedExternally)
	}
	// The row was loaded raw: decrypt the old value so the history stores
	// plaintext (to be encrypted again by saveOldValue), and encrypt the new
	// value before it is written.
	old, err := d.decValue(secret.Value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	stored, err := d.encValue(value)
	if err != nil {
		return SecretRecord{}, fmt.Errorf("encrypt secret %q: %w", name, err)
	}
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if value != old {
			if err := d.saveOldValue(ctx, tx, projectID, name, old); err != nil {
				return err
			}
		}
		secret.Value = stored
		return tx.Save(&secret).Error
	}); err != nil {
		return SecretRecord{}, fmt.Errorf("update secret %q: %w", name, err)
	}
	// The returned record carries the plaintext the caller wrote.
	secret.Value = value
	return secret, nil
}

// UpdateSecretPath replaces the KV path of an existing vault-type secret.
// Vault secrets are externally managed, so this is the only field that can
// change through the store. It returns ErrNotFound when the project has no
// secret of that name, ErrReservedSecretName when the name belongs to a
// companion the store manages itself, and ErrVaultSecretManagedExternally
// when the secret is not vault-type.
func (d *DB) UpdateSecretPath(ctx context.Context, projectID uint64, name, path string) (SecretRecord, error) {
	if path == "" {
		return SecretRecord{}, errors.New("vault secret requires a KV path")
	}
	if reservedName(name) {
		return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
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
	if secret.Type != SecretTypeVault {
		return SecretRecord{}, fmt.Errorf("secret %q: %w", name, ErrVaultSecretManagedExternally)
	}
	secret.Path = path
	if err := d.gdb.WithContext(ctx).Save(&secret).Error; err != nil {
		return SecretRecord{}, fmt.Errorf("update secret %q: %w", name, err)
	}
	return secret, nil
}

// saveOldValue pushes the value a secret is about to lose onto its companion,
// keeping the most recent MaxOldValues entries. The companion is created on
// the first rotation and removed with the secret by DeleteSecret.
func (d *DB) saveOldValue(ctx context.Context, tx *gorm.DB, projectID uint64, name, oldValue string) error {
	companion := OldValuesName(name)
	var rec SecretRecord
	err := tx.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, companion).
		First(&rec).Error
	notFound := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !notFound {
		return err
	}
	// The blob is stored encrypted as a whole: decrypt it, append the new
	// plaintext entry, and encrypt the result again.
	raw, err := d.decValue(rec.Value)
	if err != nil {
		return fmt.Errorf("decrypt old values for %q: %w", name, err)
	}
	encoded := pushOldValue(raw, oldValue)
	stored, err := d.encValue(encoded)
	if err != nil {
		return fmt.Errorf("encrypt old values for %q: %w", name, err)
	}
	if notFound {
		return tx.WithContext(ctx).Create(&SecretRecord{
			ProjectID: projectID,
			Name:      companion,
			Value:     stored,
		}).Error
	}
	rec.Value = stored
	return tx.WithContext(ctx).Save(&rec).Error
}

// DeleteSecret removes one secret by name from a project, together with every
// companion record it owns (rotation setting, version metadata, old-value
// history) and its version-index rows, so no version or previous value
// outlives the secret. It returns ErrNotFound when the project has no secret of
// that name, and ErrReservedSecretName when the name belongs to a companion the
// store manages itself.
func (d *DB) DeleteSecret(ctx context.Context, projectID uint64, name string) error {
	if reservedName(name) {
		return fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
	}
	err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.WithContext(ctx).
			Where("project_id = ? AND name = ?", projectID, name).
			Delete(&SecretRecord{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("secret %q: %w", name, ErrNotFound)
		}
		for _, companion := range companionNames(name) {
			if err := tx.WithContext(ctx).
				Where("project_id = ? AND name = ?", projectID, companion).
				Delete(&SecretRecord{}).Error; err != nil {
				return err
			}
		}
		return tx.WithContext(ctx).
			Where("project_id = ? AND name = ?", projectID, name).
			Delete(&SecretVersionIndex{}).Error
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		}
		return fmt.Errorf("delete secret %q: %w", name, err)
	}
	return nil
}
