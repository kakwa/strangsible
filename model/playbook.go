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

// ensurePlaybook returns the playbook ID for (projectID, playbook, inventory),
// creating the row if it does not exist yet.
func ensurePlaybook(tx *gorm.DB, projectID uint64, playbook, inventory string) (uint64, error) {
	name := playbook
	if inventory != "" {
		name = playbook + "@" + inventory
	}
	var pb Playbook
	err := tx.Where("project_id = ? AND name = ?", projectID, name).First(&pb).Error
	if err == nil {
		return pb.ID, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	pb = Playbook{
		ProjectID: projectID,
		Name:      name,
		Playbook:  playbook,
		Inventory: inventory,
		Options:   []byte("{}"),
	}
	if err := tx.Create(&pb).Error; err != nil {
		return 0, fmt.Errorf("insert playbook %q: %w", name, err)
	}
	return pb.ID, nil
}
