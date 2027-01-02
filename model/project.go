package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/config"
	"gorm.io/gorm"
)

// Project is the database counterpart of one project.yml entry, replaced from
// the YAML at startup; the file stays the source of truth. Names are unique.
type Project struct {
	ID         uint64 `gorm:"primaryKey"`
	Name       string `gorm:"size:255;not null;uniqueIndex"`
	Path       string `gorm:"size:1024"`
	Options    []byte `gorm:"type:jsonb"`
	Settings   []byte `gorm:"type:jsonb"`
	Schedule   string `gorm:"size:255"`
	LastSyncAt *time.Time
	FromConfig bool       `gorm:"not null;default:false"`
	Playbooks  []Playbook `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}

func (Project) TableName() string { return "projects" }

// SyncProjects replaces the projects table with the loaded project.yml at
// startup, so the file stays the source of truth while the DB gets stable IDs.
func (d *DB) SyncProjects(ctx context.Context, projects []cfg.ProjectConfig) error {
	return d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		kept := make([]string, 0, len(projects))
		for _, t := range projects {
			if err := d.syncProject(tx, t); err != nil {
				return err
			}
			kept = append(kept, t.Name)
		}
		if len(kept) == 0 {
			return tx.Where("from_config = ?", true).Delete(&Project{}).Error
		}
		return tx.Where("from_config = ? AND name NOT IN ?", true, kept).Delete(&Project{}).Error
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
	optionsB, settingsB := jsonBytes(options), jsonBytes(settings)

	var project Project
	err := tx.Where("name = ?", t.Name).First(&project).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		project = Project{Name: t.Name, Path: t.Path, Options: optionsB,
			Settings: settingsB, Schedule: t.Schedule, FromConfig: true,
		}
		if err := tx.Create(&project).Error; err != nil {
			return fmt.Errorf("insert project %q: %w", t.Name, err)
		}
	case err != nil:
		return err
	default:
		if err := tx.Model(&project).Updates(map[string]any{
			"path": t.Path, "options": optionsB,
			"settings": settingsB, "schedule": t.Schedule, "from_config": true,
		}).Error; err != nil {
			return fmt.Errorf("update project %q: %w", t.Name, err)
		}
	}
	for _, pb := range t.Playbooks {
		if err := ensurePlaybook(tx, project.ID, pb.Name, pb.Inventory); err != nil {
			return err
		}
	}
	if err := deleteStalePlaybooks(tx, project.ID, t.Playbooks); err != nil {
		return err
	}
	if err := d.syncSSHKeys(tx, project.ID, t.SSHKeys); err != nil {
		return err
	}
	return d.syncGitHostKeys(tx, project.ID, t.Git.HostKeys)
}

// deleteStalePlaybooks drops the project's playbook rows that the file no
// longer configures, so a reload cannot leave stale playbooks behind.
func deleteStalePlaybooks(tx *gorm.DB, projectID uint64, playbooks []cfg.PlaybookConfig) error {
	if len(playbooks) == 0 {
		return tx.Where("project_id = ? AND from_config = ?", projectID, true).Delete(&Playbook{}).Error
	}
	names := make([]string, 0, len(playbooks))
	for _, pb := range playbooks {
		names = append(names, pb.Name)
	}
	return tx.Where("project_id = ? AND from_config = ? AND name NOT IN ?", projectID, true, names).Delete(&Playbook{}).Error
}

// ProjectID resolves a project name to the ID of its row. An unknown
// name is ErrNotFound.
func (d *DB) ProjectID(ctx context.Context, name string) (uint64, error) {
	project, err := firstWhere[Project](d.gdb.WithContext(ctx), fmt.Errorf("project %q: %w", name, ErrNotFound), "name = ?", name)
	return project.ID, err
}

// SetProjectLastSync records when a project's git checkout was last synced.
func (d *DB) SetProjectLastSync(ctx context.Context, name string, ts time.Time) error {
	t := ts.UTC()
	return d.gdb.WithContext(ctx).Model(&Project{}).
		Where("name = ?", name).
		Update("last_sync_at", t).Error
}

// ProjectLastSync returns when a project's git checkout was last synced.
// ok is false when the project is unknown or has never been synced.
func (d *DB) ProjectLastSync(ctx context.Context, name string) (time.Time, bool, error) {
	var project Project
	err := d.gdb.WithContext(ctx).Select("last_sync_at").Where("name = ?", name).First(&project).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if project.LastSyncAt == nil || project.LastSyncAt.IsZero() {
		return time.Time{}, false, nil
	}
	return *project.LastSyncAt, true, nil
}
