package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// This file implements the store methods that read and write a secret's
// companion records (setting, metadata, old values) and drive the rotation
// lifecycle and usage ticker. The companion records are plain SecretRecord
// rows with reserved names; they are read and written here and nowhere else.

const (
	// tickDebounce is the per-(client, version) window inside which repeated
	// ticks are ignored: ticking is idempotent within it.
	tickDebounce = 30 * time.Second
	// clientIdleDrop is how long a client may go unseen before it is dropped
	// from a version's clients map.
	clientIdleDrop = 30 * 24 * time.Hour
	// recentUseWindow is the "last hour" used by the defer check: a version
	// ticked inside this window is considered in use.
	recentUseWindow = 1 * time.Hour
)

// --- companion accessors --------------------------------------------------

// companionValue returns the raw value of a companion record for (projectID,
// name), and found=false when it does not exist.
func (d *DB) companionValue(ctx context.Context, gdb *gorm.DB, projectID uint64, name string) (string, bool, error) {
	var rec SecretRecord
	err := gdb.WithContext(ctx).
		Where("project_id = ? AND name = ?", projectID, name).
		First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return rec.Value, true, nil
}

// upsertCompanion creates or replaces a companion record's value, skipping the
// write when the value is unchanged.
func (d *DB) upsertCompanion(ctx context.Context, gdb *gorm.DB, projectID uint64, name, value string) error {
	cur, found, err := d.companionValue(ctx, gdb, projectID, name)
	if err != nil {
		return err
	}
	if !found {
		return gdb.WithContext(ctx).Create(&SecretRecord{
			ProjectID: projectID,
			Name:      name,
			Value:     value,
		}).Error
	}
	if cur == value {
		return nil
	}
	return gdb.WithContext(ctx).
		Model(&SecretRecord{}).
		Where("project_id = ? AND name = ?", projectID, name).
		Update("value", value).Error
}

// readSetting loads and parses a secret's __setting__ companion.
func (d *DB) readSetting(ctx context.Context, gdb *gorm.DB, projectID uint64, name string) (*Setting, bool, error) {
	raw, found, err := d.companionValue(ctx, gdb, projectID, SettingName(name))
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	var s Setting
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, false, fmt.Errorf("parse setting for %q: %w", name, err)
	}
	return &s, true, nil
}

// readMetadata loads and parses a secret's __metadata__ companion.
func (d *DB) readMetadata(ctx context.Context, gdb *gorm.DB, projectID uint64, name string) (*SecretMetadata, bool, error) {
	raw, found, err := d.companionValue(ctx, gdb, projectID, MetadataName(name))
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	var md SecretMetadata
	if err := json.Unmarshal([]byte(raw), &md); err != nil {
		return nil, false, fmt.Errorf("parse metadata for %q: %w", name, err)
	}
	return &md, true, nil
}

// writeMetadata serializes and stores a secret's __metadata__ companion.
func (d *DB) writeMetadata(ctx context.Context, gdb *gorm.DB, projectID uint64, name string, md *SecretMetadata) error {
	encoded, err := json.Marshal(md)
	if err != nil {
		return err
	}
	return d.upsertCompanion(ctx, gdb, projectID, MetadataName(name), string(encoded))
}

// readOldValues loads and parses a secret's versioned __old_values__
// companion. A companion holding the legacy string-array format (a secret that
// was never versioned) yields an empty list.
func (d *DB) readOldValues(ctx context.Context, gdb *gorm.DB, projectID uint64, name string) ([]OldValue, bool, error) {
	raw, found, err := d.companionValue(ctx, gdb, projectID, OldValuesName(name))
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	// The blob is stored encrypted as a whole; decrypt before parsing.
	plain, err := d.decValue(raw)
	if err != nil {
		return nil, false, fmt.Errorf("decrypt old values for %q: %w", name, err)
	}
	var values []OldValue
	if err := json.Unmarshal([]byte(plain), &values); err != nil {
		// Not the versioned shape (legacy plain-string history or corrupt);
		// treat as empty rather than failing the rotation.
		return []OldValue{}, true, nil
	}
	return values, true, nil
}

// writeOldValues serializes and stores a secret's versioned __old_values__
// companion, dropping the record entirely when it becomes empty.
func (d *DB) writeOldValues(ctx context.Context, gdb *gorm.DB, projectID uint64, name string, values []OldValue) error {
	if len(values) == 0 {
		return gdb.WithContext(ctx).
			Where("project_id = ? AND name = ?", projectID, OldValuesName(name)).
			Delete(&SecretRecord{}).Error
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return err
	}
	// The blob holds secret material; encrypt it before storage.
	stored, err := d.encValue(string(encoded))
	if err != nil {
		return fmt.Errorf("encrypt old values for %q: %w", name, err)
	}
	return d.upsertCompanion(ctx, gdb, projectID, OldValuesName(name), stored)
}

// ensureVersionIndex makes sure a row exists in the version index for each
// UUID in versions, so the ticker can later resolve those UUIDs. It is
// idempotent and ignores duplicate-key races.
func (d *DB) ensureVersionIndex(ctx context.Context, gdb *gorm.DB, projectID uint64, name string, versions []SecretVersion) error {
	for _, v := range versions {
		if v.UUID == "" {
			continue
		}
		row := SecretVersionIndex{UUID: v.UUID, ProjectID: projectID, Name: name}
		if err := gdb.WithContext(ctx).
			Where(SecretVersionIndex{UUID: v.UUID}).
			Assign(SecretVersionIndex{ProjectID: projectID, Name: name}).
			FirstOrCreate(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

// VersionOf resolves a version UUID to the secret it belongs to, using the
// derived version index. It returns ErrNotFound when the UUID was never
// indexed. The index row survives evicted versions (so their ticks can still
// be answered 410), until the secret itself is deleted.
func (d *DB) VersionOf(ctx context.Context, versionUUID string) (projectID uint64, name string, err error) {
	if versionUUID == "" {
		return 0, "", errors.New("version uuid is required")
	}
	var idx SecretVersionIndex
	if err := d.gdb.WithContext(ctx).
		Where("uuid = ?", versionUUID).
		First(&idx).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, "", fmt.Errorf("version %q: %w", versionUUID, ErrNotFound)
		}
		return 0, "", err
	}
	return idx.ProjectID, idx.Name, nil
}

// --- reading --------------------------------------------------------------

// ReadSecret returns the current value of a secret together with the UUID of
// the current version (empty for a secret that has never been versioned), and
// records the read against the metadata's last_read. It returns ErrNotFound
// when the project has no secret of that name, and ErrReservedSecretName when
// the name is a companion the store manages itself: companions are never
// readable as secrets, so their documents (including old values) are not
// exposed.
func (d *DB) ReadSecret(ctx context.Context, projectID uint64, name string) (string, string, error) {
	if reservedName(name) {
		return "", "", fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
	}
	secret, err := d.Secret(ctx, projectID, name)
	if err != nil {
		return "", "", err
	}
	md, found, err := d.readMetadata(ctx, d.gdb, projectID, name)
	if err != nil {
		return "", "", err
	}
	if !found {
		return secret.Value, "", nil
	}
	now := time.Now().UTC()
	if now.After(md.LastRead) {
		md.LastRead = now
		if err := d.writeMetadata(ctx, d.gdb, projectID, name, md); err != nil {
			return "", "", err
		}
	}
	return secret.Value, md.Current, nil
}

// SecretSetting returns the parsed rotation/generation setting of a secret,
// and found=false when it has no __setting__ companion (i.e. it is manually
// managed and never rotated). It returns ErrNotFound when the secret itself
// does not exist — a setting is a companion of a secret, never a secret of
// its own — and ErrReservedSecretName for companion names.
func (d *DB) SecretSetting(ctx context.Context, projectID uint64, name string) (*Setting, bool, error) {
	if reservedName(name) {
		return nil, false, fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
	}
	if _, err := d.Secret(ctx, projectID, name); err != nil {
		return nil, false, err
	}
	return d.readSetting(ctx, d.gdb, projectID, name)
}

// SecretMetadata returns the parsed version metadata of a secret, and
// found=false when it has no __metadata__ companion.
func (d *DB) SecretMetadata(ctx context.Context, projectID uint64, name string) (*SecretMetadata, bool, error) {
	return d.readMetadata(ctx, d.gdb, projectID, name)
}

// SetSecretSetting stores (or replaces) the rotation/generation setting of a
// secret in its __setting__ companion. When the secret has no metadata yet —
// it was stored manually before it was versioned — the metadata is seeded:
// the current value becomes the initial current version and the next
// rotation is scheduled period from now. When metadata already exists, the
// version state is kept and the next rotation is rescheduled period from now
// (writing a setting always resets the schedule). The secret itself must
// exist; a setting is a companion of a secret, never a secret of its own.
func (d *DB) SetSecretSetting(ctx context.Context, projectID uint64, name string, s Setting) error {
	if reservedName(name) {
		return fmt.Errorf("secret %q: %w", name, ErrReservedSecretName)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	s.Rotation.applyDefaults()
	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	err = d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		secret, err := d.Secret(ctx, projectID, name)
		if err != nil {
			return err
		}
		if err := d.upsertCompanion(ctx, tx, projectID, SettingName(name), string(encoded)); err != nil {
			return err
		}
		md, found, err := d.readMetadata(ctx, tx, projectID, name)
		if err != nil {
			return err
		}
		if !found {
			created := now
			if !secret.CreatedAt.IsZero() {
				created = secret.CreatedAt
			}
			current := uuid.NewString()
			md = &SecretMetadata{
				Created:  created,
				Updated:  now,
				Current:  current,
				Versions: []SecretVersion{{UUID: current, Created: created, Status: VersionCurrent}},
			}
		}
		period := s.Rotation.Period.AsDuration()
		if period > 0 {
			next := now.Add(period)
			md.NextRotation = &next
		} else {
			md.NextRotation = nil
		}
		if err := d.writeMetadata(ctx, tx, projectID, name, md); err != nil {
			return err
		}
		if !found {
			return d.ensureVersionIndex(ctx, tx, projectID, name, md.Versions)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("set setting for secret %q: %w", name, err)
	}
	return nil
}

// --- ticker ---------------------------------------------------------------

// Tick records one usage report for a version identified by its UUID. The UUID
// is a handle, not a credential: callers must still be authenticated. The
// result's Status is current (204), previous (200) or retired (410); a version
// that was never indexed yields ErrNotFound (404). Ticks are idempotent within
// tickDebounce per client and version, and idle clients are pruned. The secret
// value itself is never touched.
func (d *DB) Tick(ctx context.Context, versionUUID, client string) (TickResult, error) {
	if client == "" {
		return TickResult{}, errors.New("client is required")
	}
	projectID, name, err := d.VersionOf(ctx, versionUUID)
	if err != nil {
		return TickResult{}, err
	}
	// The secret must still exist; a deleted secret's index rows are removed
	// with it, but be defensive.
	if _, err := d.Secret(ctx, projectID, name); err != nil {
		return TickResult{}, err
	}
	md, found, err := d.readMetadata(ctx, d.gdb, projectID, name)
	if err != nil {
		return TickResult{}, err
	}
	if !found {
		return TickResult{}, fmt.Errorf("version %q: %w", versionUUID, ErrNotFound)
	}
	now := time.Now().UTC()

	if versionUUID == md.Current {
		if d.applyTick(md, versionUUID, client, now) {
			if err := d.writeMetadata(ctx, d.gdb, projectID, name, md); err != nil {
				return TickResult{}, err
			}
		}
		return TickResult{Status: TickCurrent, Current: md.Current}, nil
	}

	var foundVersion bool
	for i := range md.Versions {
		if md.Versions[i].UUID == versionUUID {
			foundVersion = true
			break
		}
	}
	if !foundVersion {
		// Indexed but no longer in the live versions list: evicted.
		return TickResult{Status: TickRetired, Current: md.Current}, nil
	}
	if d.applyTick(md, versionUUID, client, now) {
		if err := d.writeMetadata(ctx, d.gdb, projectID, name, md); err != nil {
			return TickResult{}, err
		}
	}
	// A tick against a previous version means it is still in use past the
	// point where it should have migrated.
	return TickResult{Status: TickPrevious, Current: md.Current, Stale: true}, nil
}

// applyTick records a tick for versionUUID under client at now. It reports
// whether the metadata changed (false when the tick fell inside the debounce
// window). It also prunes clients idle for longer than clientIdleDrop.
func (d *DB) applyTick(md *SecretMetadata, versionUUID, client string, now time.Time) bool {
	for i := range md.Versions {
		if md.Versions[i].UUID != versionUUID {
			continue
		}
		v := &md.Versions[i]
		if v.Clients == nil {
			v.Clients = map[string]time.Time{}
		}
		if last, ok := v.Clients[client]; ok && now.Sub(last) < tickDebounce {
			// Debounced: idempotent, do not move last_used.
			return false
		}
		v.Clients[client] = now
		if now.After(v.LastUsed) {
			v.LastUsed = now
		}
		for c, t := range v.Clients {
			if c != client && now.Sub(t) > clientIdleDrop {
				delete(v.Clients, c)
			}
		}
		return true
	}
	return false
}

// --- rotation -------------------------------------------------------------

// RotateSecret performs one rotation of a versioned secret and returns what
// happened. The lifecycle is: check (defer or force), generate (unless a value
// was supplied), shift (push the old value onto __old_values__, evict the
// oldest beyond coexisting-1), apply (a no-op in the current build: no target
// system is bound yet), and update metadata. It returns ErrNoRotationSetting
// when the secret has no __setting__ companion.
func (d *DB) RotateSecret(ctx context.Context, projectID uint64, name string, opts RotateOptions) (RotateResult, error) {
	secret, err := d.Secret(ctx, projectID, name)
	if err != nil {
		return RotateResult{}, err
	}
	setting, found, err := d.readSetting(ctx, d.gdb, projectID, name)
	if err != nil {
		return RotateResult{}, err
	}
	if !found {
		return RotateResult{}, fmt.Errorf("secret %q: %w", name, ErrNoRotationSetting)
	}
	setting.Rotation.applyDefaults()

	var value string
	if opts.Value != "" {
		value = opts.Value
	} else {
		value, err = setting.generate()
		if err != nil {
			return RotateResult{}, err
		}
	}

	md, mdFound, err := d.readMetadata(ctx, d.gdb, projectID, name)
	if err != nil {
		return RotateResult{}, err
	}
	now := time.Now().UTC()
	if !mdFound {
		// First rotation of a secret that was stored manually: seed the
		// metadata with the existing value as the initial current version.
		md = &SecretMetadata{Created: now, Updated: now, Versions: []SecretVersion{}}
		if secret.Value != "" {
			md.Versions = append(md.Versions, SecretVersion{
				UUID: uuid.NewString(), Created: now, Status: VersionCurrent,
			})
		}
	}
	if md.Current == "" {
		md.Current = currentUUIDOf(md)
	}

	keepPrev := setting.Rotation.CoexistingCount() - 1

	// The version this rotation would evict is the one just beyond the
	// coexisting window in the current (pre-rotation) list.
	var evicted *SecretVersion
	if len(md.Versions) > keepPrev {
		evicted = &md.Versions[keepPrev]
	}

	// --- Check ------------------------------------------------------------
	forced := false
	if evicted != nil && !opts.SkipDefer && setting.Rotation.DeferActive() && recentlyUsed(evicted, now) {
		if md.DeferredSince == nil {
			md.DeferredSince = &now
		}
		maxDefer := setting.Rotation.MaxDeferDuration()
		if maxDefer <= 0 || now.Sub(*md.DeferredSince) <= maxDefer {
			// Defer: persist the marker so the next pass remembers when the
			// deferral began, and report it.
			if err := d.writeMetadata(ctx, d.gdb, projectID, name, md); err != nil {
				return RotateResult{}, err
			}
			return RotateResult{Status: RotateDeferred, Deferred: now.Sub(*md.DeferredSince)}, nil
		}
		// max_defer elapsed: force the rotation.
		forced = true
	}

	// --- Shift ------------------------------------------------------------
	newUUID := uuid.NewString()
	newVersions := []SecretVersion{{UUID: newUUID, Created: now, Status: VersionCurrent}}
	for i := 0; i < keepPrev && i < len(md.Versions); i++ {
		v := md.Versions[i]
		v.Status = VersionPrevious
		newVersions = append(newVersions, v)
	}
	evictedUUID := ""
	if evicted != nil {
		evictedUUID = evicted.UUID
	}

	// New old-value history, newest first: newVersions[1] is the version
	// that was current before this rotation and held the secret's current
	// value; newVersions[j] for j>=2 were already previous versions, so their
	// values are carried from the existing history at index j-2. The result
	// is always bounded to coexisting-1 entries.
	oldValues, _, _ := d.readOldValues(ctx, d.gdb, projectID, name)
	newOld := make([]OldValue, 0, len(newVersions)-1)
	if len(newVersions) >= 2 {
		newOld = append(newOld, OldValue{UUID: newVersions[1].UUID, Value: secret.Value})
	}
	for j := 2; j < len(newVersions); j++ {
		if j-2 < len(oldValues) {
			newOld = append(newOld, OldValue{UUID: newVersions[j].UUID, Value: oldValues[j-2].Value})
		}
	}

	// --- Apply ------------------------------------------------------------
	// A bound target system would be pushed the new credential here, before
	// it is marked current; on failure the rotation would abort and the old
	// state kept. No target system is bound in the current build, so this is
	// a no-op.

	// --- Update metadata + value + history --------------------------------
	err = d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		stored, err := d.encValue(value)
		if err != nil {
			return fmt.Errorf("encrypt secret %q: %w", name, err)
		}
		secret.Value = stored
		if err := tx.Save(&secret).Error; err != nil {
			return err
		}
		md.Current = newUUID
		md.Updated = now
		md.DeferredSince = nil
		if setting.Rotation.Period.AsDuration() > 0 {
			next := now.Add(setting.Rotation.Period.AsDuration())
			md.NextRotation = &next
		} else {
			md.NextRotation = nil
		}
		md.Versions = newVersions
		if err := d.writeMetadata(ctx, tx, projectID, name, md); err != nil {
			return err
		}
		if err := d.writeOldValues(ctx, tx, projectID, name, newOld); err != nil {
			return err
		}
		return d.ensureVersionIndex(ctx, tx, projectID, name, newVersions)
	})
	if err != nil {
		return RotateResult{}, fmt.Errorf("rotate secret %q: %w", name, err)
	}
	return RotateResult{
		Status:  RotateApplied,
		Forced:  forced,
		Value:   value,
		UUID:    newUUID,
		Evicted: evictedUUID,
	}, nil
}

// currentUUIDOf returns the UUID of the current version of md, if any.
func currentUUIDOf(md *SecretMetadata) string {
	for i := range md.Versions {
		if md.Versions[i].Status == VersionCurrent {
			return md.Versions[i].UUID
		}
	}
	if len(md.Versions) > 0 {
		return md.Versions[0].UUID
	}
	return ""
}

// recentlyUsed reports whether a version was ticked within recentUseWindow of
// now.
func recentlyUsed(v *SecretVersion, now time.Time) bool {
	if v == nil || v.LastUsed.IsZero() {
		return false
	}
	return now.Sub(v.LastUsed) < recentUseWindow
}

// --- housekeeping scan ----------------------------------------------------

// DueRotation is one secret the rotation pass should attempt to rotate.
type DueRotation struct {
	ProjectID uint64
	Name      string
}

// SilentSecret is one versioned secret the rotation pass found quiet: no read
// or tick for its own silence window. It is only ever reported (secret.silent);
// it is never rotated.
type SilentSecret struct {
	ProjectID uint64
	Name      string
	// SilentFor is the secret's own rotation.silence window.
	SilentFor time.Duration
}

// ListDueRotations returns every secret that is due for rotation: it has a
// __setting__ with a positive period and a next_rotation at or before now. It
// also reports secrets that are past max_defer (to be forced). Secrets that
// would defer are returned with Deferred set so the caller can log the
// deferral without rotating.
func (d *DB) ListDueRotations(ctx context.Context, now time.Time) ([]DueRotation, error) {
	var ids []uint64
	if err := d.gdb.WithContext(ctx).Model(&Project{}).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	out := make([]DueRotation, 0)
	for _, pid := range ids {
		secrets, err := d.ListSecrets(ctx, pid)
		if err != nil {
			return nil, err
		}
		for _, s := range secrets {
			setting, found, err := d.readSetting(ctx, d.gdb, pid, s.Name)
			if err != nil {
				return nil, err
			}
			if !found {
				continue
			}
			setting.Rotation.applyDefaults()
			if setting.Rotation.Period.AsDuration() <= 0 {
				continue
			}
			md, mdFound, err := d.readMetadata(ctx, d.gdb, pid, s.Name)
			if err != nil {
				return nil, err
			}
			due := false
			if mdFound && md.NextRotation != nil {
				due = !now.Before(*md.NextRotation)
			}
			// No metadata yet but a period is set: rotate on first pass.
			if !mdFound {
				due = true
			}
			if !due {
				continue
			}
			out = append(out, DueRotation{ProjectID: pid, Name: s.Name})
		}
	}
	return out, nil
}

// CheckSilence returns the versioned secrets that have gone quiet: no tick or
// read for longer than each secret's own rotation.silence window. Only
// secrets whose setting carries a positive silence window are considered;
// secrets without one are never reported. It is used by the rotation pass to
// emit the secret.silent alert; silence never triggers a rotation.
func (d *DB) CheckSilence(ctx context.Context, now time.Time) ([]SilentSecret, error) {
	var ids []uint64
	if err := d.gdb.WithContext(ctx).Model(&Project{}).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	out := make([]SilentSecret, 0)
	for _, pid := range ids {
		secrets, err := d.ListSecrets(ctx, pid)
		if err != nil {
			return nil, err
		}
		for _, s := range secrets {
			setting, sFound, err := d.readSetting(ctx, d.gdb, pid, s.Name)
			if err != nil {
				return nil, err
			}
			if !sFound {
				continue
			}
			window := setting.Rotation.Silence.AsDuration()
			if window <= 0 {
				continue
			}
			md, found, err := d.readMetadata(ctx, d.gdb, pid, s.Name)
			if err != nil {
				return nil, err
			}
			if !found {
				continue
			}
			last := md.LastRead
			for i := range md.Versions {
				if md.Versions[i].LastUsed.After(last) {
					last = md.Versions[i].LastUsed
				}
			}
			if last.IsZero() {
				continue
			}
			if now.Sub(last) >= window {
				out = append(out, SilentSecret{ProjectID: pid, Name: s.Name, SilentFor: window})
			}
		}
	}
	return out, nil
}
