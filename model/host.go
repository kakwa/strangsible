package store

import "time"

// Host is one appearance of a hostname in a context; (project_id, name,
// playbook, inventory) is the unique key, and PruneHosts drops stale hosts.
type Host struct {
	ID           uint64  `gorm:"primaryKey"`
	ProjectID    uint64  `gorm:"not null;index;uniqueIndex:idx_host_context,priority:1"`
	Project      Project `gorm:"foreignKey:ProjectID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name         string  `gorm:"size:255;not null;uniqueIndex:idx_host_context,priority:2"`
	Playbook     string  `gorm:"size:512;not null;uniqueIndex:idx_host_context,priority:3"`
	Inventory    string  `gorm:"size:1024;not null;uniqueIndex:idx_host_context,priority:4"`
	IP           string
	User         string
	Groups       string `gorm:"size:2048"` // comma-separated group names
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
	LastRunAt    time.Time
	LastStatus   string
	LastChangeAt *time.Time
	Facts        []byte `gorm:"type:jsonb"`
}

func (Host) TableName() string { return "hosts" }
