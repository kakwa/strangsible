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

// Project is the database counterpart of one project.yml entry. Its
// content is replaced from the YAML at startup, so the file stays the source
// of truth while the API and foreign keys can refer to stable numeric IDs.
// Options, Playbooks and Settings are jsonb columns mirroring the YAML.
// Project names are globally unique: a project is addressed by its
// name alone.
type Project struct {
	ID        uint64 `gorm:"primaryKey"`
	Name      string `gorm:"size:255;not null;uniqueIndex"`
	Path      string `gorm:"size:1024"`
	Options   []byte `gorm:"type:jsonb"`
	Playbooks []byte `gorm:"type:jsonb"`
	Settings  []byte `gorm:"type:jsonb"`
	Schedule  string `gorm:"size:255"`
	Hosts     []Host `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}

func (Project) TableName() string { return "projects" }

// SyncProjects replaces the projects table with the contents of the
// loaded project.yml. Called at startup (after any git checkout has been
// refreshed), so the file remains the source of truth while the database gets
// stable IDs and foreign keys for hosts and runs.
func (d *DB) SyncProjects(ctx context.Context, projects []cfg.ProjectConfig) error {
	return d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		kept := make(map[string]struct{}, len(projects))
		for _, t := range projects {
			if err := d.syncProject(tx, t); err != nil {
				return err
			}
			kept[t.Name] = struct{}{}
		}
		return deleteStaleProjects(tx, kept)
	})
}

// syncProject inserts or overwrites one project from the YAML. The file
// is authoritative for every configured field, including empty ones.
func (d *DB) syncProject(tx *gorm.DB, t cfg.ProjectConfig) error {
	options := make(map[string]cfg.PlaybookOptions, len(t.Playbooks))
	for _, pb := range t.Playbooks {
		options[pb.Name] = pb.Options
	}
	settings := struct {
		Path        string                `json:"path"`
		Git         cfg.GitConfig         `json:"git,omitempty"`
		Retention   cfg.RetentionConfig   `json:"retention,omitempty"`
		HostCleanup cfg.HostCleanupConfig `json:"host_cleanup,omitempty"`
		Vars        map[string]string     `json:"vars,omitempty"`
	}{
		Path: t.Path, Git: t.Git, Retention: t.Retention, HostCleanup: t.HostCleanup,
		Vars: t.Vars,
	}
	playbooks := t.Playbooks
	if playbooks == nil {
		playbooks = []cfg.PlaybookConfig{}
	}
	optionsB, playbooksB, settingsB := jsonBytes(options), jsonBytes(playbooks), jsonBytes(settings)

	var project Project
	err := tx.Where("name = ?", t.Name).First(&project).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		project = Project{Name: t.Name, Path: t.Path, Options: optionsB,
			Playbooks: playbooksB, Settings: settingsB, Schedule: t.Schedule,
		}
		if err := tx.Create(&project).Error; err != nil {
			return fmt.Errorf("insert project %q: %w", t.Name, err)
		}
	case err != nil:
		return err
	default:
		if err := tx.Model(&project).Updates(map[string]any{
			"path": t.Path, "options": optionsB, "playbooks": playbooksB,
			"settings": settingsB, "schedule": t.Schedule,
		}).Error; err != nil {
			return fmt.Errorf("update project %q: %w", t.Name, err)
		}
	}
	if err := d.syncSSHKeys(tx, project.ID, t.SSHKeys); err != nil {
		return err
	}
	return d.syncGitHostKeys(tx, project.ID, t.Git.HostKeys)
}

// syncGitHostKeys stores the host keys of a project's git server that are
// declared trusted in project.yml as approved records, like syncSSHKeys does
// for client keys. The file stays the source of truth: a declared key
// supersedes any stored decision for the same host, while keys decided
// through the API for other hosts are untouched.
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

// deleteStaleProjects drops projects removed from the file, with their
// hosts and history, so a reload cannot leave stale data behind.
func deleteStaleProjects(tx *gorm.DB, kept map[string]struct{}) error {
	var existing []Project
	if err := tx.Find(&existing).Error; err != nil {
		return err
	}
	for _, project := range existing {
		if _, ok := kept[project.Name]; ok {
			continue
		}
		if err := deleteProject(tx, project.ID); err != nil {
			return err
		}
	}
	return nil
}

// deleteProject removes one project; the foreign keys cascade to its
// hosts, runs, per-host history and SSH key material, so the project row
// itself is all that needs deleting.
func deleteProject(tx *gorm.DB, id uint64) error {
	return tx.Delete(&Project{}, "id = ?", id).Error
}

// ProjectName resolves a project ID to its name; it returns ErrNotFound when
// no project has that ID.
func (d *DB) ProjectName(ctx context.Context, projectID uint64) (string, error) {
	var project Project
	if err := d.gdb.WithContext(ctx).
		Where("id = ?", projectID).
		First(&project).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", fmt.Errorf("project %d: %w", projectID, ErrNotFound)
		}
		return "", err
	}
	return project.Name, nil
}

// ensureProject returns the project ID for a run's project, creating a
// placeholder project when a run arrives before the startup sync (as in
// tests and for ad-hoc projects).
func ensureProject(tx *gorm.DB, name string) (uint64, error) {
	var project Project
	err := tx.Where("name = ?", name).First(&project).Error
	if err == nil {
		return project.ID, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	project = Project{Name: name, Options: []byte("{}"), Playbooks: []byte("[]"), Settings: []byte("{}")}
	if err := tx.Create(&project).Error; err != nil {
		return 0, fmt.Errorf("insert project %q: %w", name, err)
	}
	return project.ID, nil
}
