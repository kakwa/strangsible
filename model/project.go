package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/kakwa/strangsible/config"
	"gorm.io/gorm"
)

// Project is the database counterpart of one project.yml entry, replaced from
// the YAML at startup; the file stays the source of truth. Names are unique.
type Project struct {
	ID        uint64     `gorm:"primaryKey"`
	Name      string     `gorm:"size:255;not null;uniqueIndex"`
	Path      string     `gorm:"size:1024"`
	Options   []byte     `gorm:"type:jsonb"`
	Settings  []byte     `gorm:"type:jsonb"`
	Schedule  string     `gorm:"size:255"`
	Playbooks []Playbook `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}

func (Project) TableName() string { return "projects" }

// SyncProjects replaces the projects table with the loaded project.yml at
// startup, so the file stays the source of truth while the DB gets stable IDs.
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
	optionsB, settingsB := jsonBytes(options), jsonBytes(settings)

	var project Project
	err := tx.Where("name = ?", t.Name).First(&project).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		project = Project{Name: t.Name, Path: t.Path, Options: optionsB,
			Settings: settingsB, Schedule: t.Schedule,
		}
		if err := tx.Create(&project).Error; err != nil {
			return fmt.Errorf("insert project %q: %w", t.Name, err)
		}
	case err != nil:
		return err
	default:
		if err := tx.Model(&project).Updates(map[string]any{
			"path": t.Path, "options": optionsB,
			"settings": settingsB, "schedule": t.Schedule,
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
// longer configures, so a reload cannot leave stale playbooks behind. The
// hosts of a removed playbook go with it through the foreign key.
func deleteStalePlaybooks(tx *gorm.DB, projectID uint64, playbooks []cfg.PlaybookConfig) error {
	kept := make(map[string]struct{}, len(playbooks))
	for _, pb := range playbooks {
		kept[pb.Name] = struct{}{}
	}
	var existing []Playbook
	if err := tx.Where("project_id = ?", projectID).Find(&existing).Error; err != nil {
		return err
	}
	for _, pb := range existing {
		if _, ok := kept[pb.Name]; ok {
			continue
		}
		if err := tx.Delete(&Playbook{}, "id = ?", pb.ID).Error; err != nil {
			return err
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
		// Foreign keys cascade to hosts, runs, per-host history and SSH key
		// material, so the project row is all that needs deleting.
		if err := tx.Delete(&Project{}, "id = ?", project.ID).Error; err != nil {
			return err
		}
	}
	return nil
}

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
