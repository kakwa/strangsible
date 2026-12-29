package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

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

func (d *DB) ListHosts(ctx context.Context) ([]HostRecord, error) {
	// The project name is the project exposed by the APIs; it is not stored
	// on hosts anymore, so the host view joins projects to get it.
	type hostWithRunRow struct {
		Host
		Project        string     `gorm:"column:project"`
		RunID          *uint64    `gorm:"column:last_run_id"`
		RunPlaybook    *string    `gorm:"column:last_run_playbook"`
		RunStartedAt   *time.Time `gorm:"column:last_run_started_at"`
		RunDurationMS  *int64     `gorm:"column:last_run_duration_ms"`
		RunExitCode    *int       `gorm:"column:last_run_exit_code"`
		RunSuccess     *bool      `gorm:"column:last_run_success"`
		RunStatus      *string    `gorm:"column:last_run_status"`
		RunOk          *int       `gorm:"column:last_run_ok"`
		RunChanged     *int       `gorm:"column:last_run_changed"`
		RunFailed      *int       `gorm:"column:last_run_failed"`
		RunUnreachable *int       `gorm:"column:last_run_unreachable"`
		RunSkipped     *int       `gorm:"column:last_run_skipped"`
		RunRescued     *int       `gorm:"column:last_run_rescued"`
		RunIgnored     *int       `gorm:"column:last_run_ignored"`
	}
	var rows []hostWithRunRow
	// Show only each hostname's latest recap per project; ROW_NUMBER (not
	// DISTINCT ON) keeps the query portable to SQLite.
	if err := d.gdb.WithContext(ctx).
		Raw(`WITH latest_hosts AS (
				SELECT * FROM (
					SELECT h.*, c.name AS project,
						ROW_NUMBER() OVER (
							PARTITION BY c.name, h.name
							ORDER BY (h.last_run_at IS NULL) DESC, h.last_run_at DESC, h.id DESC
						) AS rn
					FROM hosts h
					JOIN projects c ON c.id = h.project_id
				) h
				WHERE h.rn = 1
			), latest_runs AS (
				SELECT * FROM (
					SELECT c.name AS project, h.name AS hostname, r.playbook,
						hr.run_id, hr.status, hr.ok, hr.changed, hr.failed,
						hr.unreachable, hr.skipped, hr.rescued, hr.ignored,
						r.started_at, r.duration_ms, r.exit_code, r.success,
						ROW_NUMBER() OVER (
							PARTITION BY c.name, h.name, r.playbook
							ORDER BY r.id DESC
						) AS rn
					FROM host_runs hr
					JOIN hosts h ON h.id = hr.host_id
					JOIN projects c ON c.id = h.project_id
					JOIN runs r ON r.id = hr.run_id
				) rr
				WHERE rr.rn = 1
			)
			SELECT lh.*,
				lr.playbook AS last_run_playbook,
				lr.run_id AS last_run_id,
				lr.started_at AS last_run_started_at,
				lr.duration_ms AS last_run_duration_ms,
				lr.exit_code AS last_run_exit_code,
				lr.success AS last_run_success,
				lr.status AS last_run_status,
				lr.ok AS last_run_ok,
				lr.changed AS last_run_changed,
				lr.failed AS last_run_failed,
				lr.unreachable AS last_run_unreachable,
				lr.skipped AS last_run_skipped,
				lr.rescued AS last_run_rescued,
				lr.ignored AS last_run_ignored
			FROM latest_hosts lh
			LEFT JOIN latest_runs lr
				ON lr.project = lh.project AND lr.hostname = lh.name
			ORDER BY lh.project, lh.name, lr.playbook`).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]HostRecord, 0, len(rows))
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		key := row.Project + "\x00" + row.Name
		pos, ok := index[key]
		if !ok {
			out = append(out, fromHostModel(row.Host, row.Project))
			pos = len(out) - 1
			index[key] = pos
		}
		if row.RunID == nil {
			continue
		}
		run := HostRunRecord{
			RunID:      *row.RunID,
			Project:    row.Project,
			Host:       row.Name,
			Playbook:   deref(row.RunPlaybook),
			StartedAt:  deref(row.RunStartedAt),
			DurationMS: deref(row.RunDurationMS),
			ExitCode:   deref(row.RunExitCode),
			Success:    deref(row.RunSuccess),
			Status:     deref(row.RunStatus),
			TaskCounters: TaskCounters{
				Ok:          deref(row.RunOk),
				Changed:     deref(row.RunChanged),
				Failed:      deref(row.RunFailed),
				Unreachable: deref(row.RunUnreachable),
				Skipped:     deref(row.RunSkipped),
				Rescued:     deref(row.RunRescued),
				Ignored:     deref(row.RunIgnored),
			},
		}
		record := &out[pos]
		if record.LastRuns == nil {
			record.LastRuns = make(map[string]HostRunRecord)
		}
		record.LastRuns[run.Playbook] = run
		if record.LastRun == nil || run.RunID > record.LastRun.RunID {
			latest := run
			record.LastRun = &latest
		}
	}
	return out, nil
}

// ensureRunHosts resolves one run's hosts by project, name, playbook and
// inventory, creating the missing ones; identity spans all four fields.
func ensureRunHosts(tx *gorm.DB, projectID uint64, run RunRecord, names []string, seenAt time.Time) (map[string]uint64, error) {
	ids := map[string]uint64{}
	if len(names) == 0 {
		return ids, nil
	}
	var existing []Host
	if err := tx.Where("project_id = ? AND playbook = ? AND inventory = ? AND name IN ?",
		projectID, run.Playbook, run.Inventory, names).Find(&existing).Error; err != nil {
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
			ProjectID: projectID,
			Name:      n, Playbook: run.Playbook, Inventory: run.Inventory,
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
func saveHostRecaps(tx *gorm.DB, in RunInput, runID uint64, hostIDs map[string]uint64) error {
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
	for id := range ids {
		if err := tx.Model(&Host{}).Where("id = ?", id).Update("last_change_at", at).Error; err != nil {
			return err
		}
	}
	return nil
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
		Select("id", "first_seen_at", "last_seen_at").
		Where("project_id IN (SELECT id FROM projects WHERE name = ?)", project).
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
