package store

import (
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

// ensurePlaybook creates the (projectID, name) row if it does not exist yet.
func ensurePlaybook(tx *gorm.DB, projectID uint64, playbook, inventory string) error {
	var pb Playbook
	if err := tx.Where(Playbook{ProjectID: projectID, Name: playbook}).
		Attrs(Playbook{Playbook: playbook, Inventory: inventory, Options: []byte("{}")}).
		FirstOrCreate(&pb).Error; err != nil {
		return fmt.Errorf("insert playbook %q: %w", playbook, err)
	}
	return nil
}
