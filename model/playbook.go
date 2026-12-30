package store

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// Playbook defines how to run a playbook within a project: the playbook file,
// its inventory association, and execution options.
type Playbook struct {
	ID        uint64  `gorm:"primaryKey"`
	ProjectID uint64  `gorm:"not null;index;uniqueIndex:idx_playbook_project_name,priority:1"`
	Project   Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name      string  `gorm:"size:255;not null;uniqueIndex:idx_playbook_project_name,priority:2"`
	Playbook  string  `gorm:"size:512;not null"`
	Inventory string  `gorm:"size:1024;not null"`
	Options   []byte  `gorm:"type:jsonb"`
}

func (Playbook) TableName() string { return "playbooks" }

// ensurePlaybook creates the (projectID, name) row if it does not exist yet;
// callers only need to know whether it succeeded. Project config validation
// already rejects duplicate playbook names, so the name alone is unique.
func ensurePlaybook(tx *gorm.DB, projectID uint64, playbook, inventory string) error {
	var pb Playbook
	err := tx.Where("project_id = ? AND name = ?", projectID, playbook).First(&pb).Error
	if err == nil {
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	pb = Playbook{
		ProjectID: projectID,
		Name:      playbook,
		Playbook:  playbook,
		Inventory: inventory,
		Options:   []byte("{}"),
	}
	if err := tx.Create(&pb).Error; err != nil {
		return fmt.Errorf("insert playbook %q: %w", playbook, err)
	}
	return nil
}
