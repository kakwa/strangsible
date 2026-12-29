package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Host belongs to a Playbook; (playbook_id, name) is the unique key.
type Host struct {
	ID           uint64   `gorm:"primaryKey"`
	PlaybookID   uint64   `gorm:"not null;index;uniqueIndex:idx_host_playbook_name,priority:1"`
	Playbook     Playbook `gorm:"foreignKey:PlaybookID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Name         string   `gorm:"size:255;not null;uniqueIndex:idx_host_playbook_name,priority:2"`
	IP           string
	IPv4         string
	IPv6         string
	User         string
	Groups       string `gorm:"size:2048"` // comma-separated group names
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
	LastRunAt    time.Time
	LastStatus   string
	LastChangeAt *time.Time
	Facts        []byte `gorm:"type:jsonb"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (Host) TableName() string { return "hosts" }

// ListHosts returns the latest state of each host per project, with its newest
// recap per playbook attached.
func (d *DB) ListHosts(ctx context.Context) ([]HostRecord, error) {
	var hosts []Host
	if err := d.gdb.WithContext(ctx).
		Preload("Playbook.Project").
		Order("last_run_at DESC, id DESC").
		Find(&hosts).Error; err != nil {
		return nil, err
	}

	// Deduplicate by (project, name), keeping the most recently run row.
	out := make([]HostRecord, 0, len(hosts))
	index := make(map[string]int, len(hosts))
	for _, h := range hosts {
		project := h.Playbook.Project.Name
		key := project + "\x00" + h.Name
		if _, ok := index[key]; ok {
			continue
		}
		index[key] = len(out)
		out = append(out, fromHostModel(h, project))
	}

	// Load host runs newest-first and keep the latest per (project, host, playbook).
	type runRow struct {
		HostRun
		Project    string    `gorm:"column:project"`
		HostName   string    `gorm:"column:hostname"`
		Playbook   string    `gorm:"column:playbook"`
		StartedAt  time.Time `gorm:"column:started_at"`
		DurationMS int64     `gorm:"column:duration_ms"`
		ExitCode   int       `gorm:"column:exit_code"`
		Success    bool      `gorm:"column:success"`
	}
	var runRows []runRow
	if err := d.gdb.WithContext(ctx).Model(&HostRun{}).
		Joins("JOIN hosts h ON h.id = host_runs.host_id").
		Joins("JOIN playbooks p ON p.id = h.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Joins("JOIN runs r ON r.id = host_runs.run_id").
		Select("host_runs.*, c.name AS project, h.name AS hostname, r.playbook, r.started_at, r.duration_ms, r.exit_code, r.success").
		Order("r.id DESC").
		Scan(&runRows).Error; err != nil {
		return nil, err
	}

	for _, r := range runRows {
		key := r.Project + "\x00" + r.HostName
		pos, ok := index[key]
		if !ok {
			continue
		}
		record := &out[pos]
		if record.LastRuns == nil {
			record.LastRuns = make(map[string]HostRunRecord)
		}
		if _, exists := record.LastRuns[r.Playbook]; exists {
			continue
		}
		run := HostRunRecord{
			RunID:        r.RunID,
			Project:      r.Project,
			Host:         r.HostName,
			Playbook:     r.Playbook,
			StartedAt:    r.StartedAt,
			DurationMS:   r.DurationMS,
			ExitCode:     r.ExitCode,
			Success:      r.Success,
			Status:       r.Status,
			TaskCounters: r.TaskCounters,
		}
		record.LastRuns[r.Playbook] = run
		if record.LastRun == nil || run.RunID.String() > record.LastRun.RunID.String() {
			latest := run
			record.LastRun = &latest
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ensureRunHosts resolves one run's hosts within its playbook, creating missing ones.
func ensureRunHosts(tx *gorm.DB, playbookID uint64, names []string, seenAt time.Time) (map[string]uint64, error) {
	ids := map[string]uint64{}
	if len(names) == 0 {
		return ids, nil
	}
	var existing []Host
	if err := tx.Where("playbook_id = ? AND name IN ?", playbookID, names).Find(&existing).Error; err != nil {
		return nil, err
	}
	for _, h := range existing {
		ids[h.Name] = h.ID
	}
	for _, n := range names {
		if _, ok := ids[n]; ok {
			continue
		}
		h := Host{
			PlaybookID:  playbookID,
			Name:        n,
			FirstSeenAt: seenAt,
		}
		if err := tx.Create(&h).Error; err != nil {
			return nil, fmt.Errorf("insert host %q: %w", n, err)
		}
		ids[n] = h.ID
	}
	return ids, nil
}

// saveHostRecaps writes the per-host recap row, refreshing each host's latest
// appearance and facts; per-task history is written by saveTaskResults.
func saveHostRecaps(tx *gorm.DB, in RunInput, runID uuid.UUID, hostIDs map[string]uint64) error {
	for _, h := range in.Hosts {
		status := "ok"
		switch {
		case h.Failed > 0:
			status = "failed"
		case h.Unreachable > 0:
			status = "unreachable"
		case h.Changed > 0:
			status = "changed"
		}
		updates := map[string]any{
			"last_seen_at": in.Run.FinishedAt,
			"last_run_at":  in.Run.FinishedAt,
			"last_status":  status,
		}
		if facts := in.Facts[h.Host]; len(facts) > 0 {
			updates["facts"] = []byte(facts)
		}
		hostID := hostIDs[h.Host]
		if err := tx.Model(&Host{}).Where("id = ?", hostID).Updates(updates).Error; err != nil {
			return err
		}
		hr := HostRun{RunID: runID, HostID: hostID, Status: h.Status, TaskCounters: h.TaskCounters}
		if err := tx.Create(&hr).Error; err != nil {
			return fmt.Errorf("insert host run: %w", err)
		}
	}
	return nil
}

func touchChangedHosts(tx *gorm.DB, ids map[uint64]struct{}, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	list := make([]uint64, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	return tx.Model(&Host{}).Where("id IN ?", list).Update("last_change_at", at).Error
}

// PruneHosts removes hosts of one project last seen in a playbook recap older
// than delay, deleting their per-host history in the same transaction.
func (d *DB) PruneHosts(ctx context.Context, project string, delay time.Duration) (int64, error) {
	if delay <= 0 {
		return 0, nil
	}

	type candidate struct {
		ID          uint64
		FirstSeenAt time.Time
		LastSeenAt  time.Time
	}
	var rows []candidate
	if err := d.gdb.WithContext(ctx).Model(&Host{}).
		Select("hosts.id", "hosts.first_seen_at", "hosts.last_seen_at").
		Joins("JOIN playbooks p ON p.id = hosts.playbook_id").
		Joins("JOIN projects c ON c.id = p.project_id").
		Where("c.name = ?", project).
		Scan(&rows).Error; err != nil {
		return 0, fmt.Errorf("list hosts for cleanup: %w", err)
	}

	cutoff := time.Now().UTC().Add(-delay)
	ids := make([]uint64, 0, len(rows))
	for _, h := range rows {
		lastSeen := h.LastSeenAt
		if lastSeen.IsZero() {
			lastSeen = h.FirstSeenAt
		}
		if !lastSeen.IsZero() && lastSeen.Before(cutoff) {
			ids = append(ids, h.ID)
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}

	var affected int64
	if err := d.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, table := range []struct {
			name  string
			model any
		}{
			{"host runs", &HostRun{}},
			{"task results", &TaskRunResult{}},
			{"task states", &TaskState{}},
		} {
			if err := tx.Where("host_id IN ?", ids).Delete(table.model).Error; err != nil {
				return fmt.Errorf("delete %s: %w", table.name, err)
			}
		}
		res := tx.Where("id IN ?", ids).Delete(&Host{})
		if res.Error != nil {
			return fmt.Errorf("delete hosts: %w", res.Error)
		}
		affected = res.RowsAffected
		return nil
	}); err != nil {
		return 0, err
	}
	return affected, nil
}

func fromHostModel(h Host, project string) HostRecord {
	groups := []string{}
	for _, g := range strings.Split(h.Groups, ",") {
		if g != "" {
			groups = append(groups, g)
		}
	}
	return HostRecord{
		Project:      project,
		Name:         h.Name,
		IP:           h.IP,
		User:         h.User,
		Groups:       groups,
		FirstSeenAt:  h.FirstSeenAt,
		LastSeenAt:   h.LastSeenAt,
		LastRunAt:    h.LastRunAt,
		LastStatus:   h.LastStatus,
		LastChangeAt: h.LastChangeAt,
		Facts:        json.RawMessage(h.Facts),
	}
}
