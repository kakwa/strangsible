// Command strangsible-seed fills a fresh strangsible database with a deterministic
// test dataset: projects, playbooks, hosts and past playbook runs (a share
// of them failed). It also creates three UI accounts (password equal to the
// login) with grants for all, one and two projects. It goes through the
// real store APIs, so the generated rows are exactly what the server, API and
// UI read.
//
// Examples:
//
//	go run ./tests/seed -dsn ./strangsible-seed.db -reset
//	go run ./tests/seed -dsn 'postgres://user:pass@localhost/strangsible_seed' -config-dir ./tests/seed/generated
//
// The project database must be empty. -reset deletes a SQLite file first; a
// PostgreSQL database has to be created empty. -config-dir writes the matching
// server.yml, project.yml and per-project .strangsible.yml files so the server
// can be started with the same projects/playbooks the seed uses. See
// README.md in this directory for the full procedure.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
)

type options struct {
	DSN          string
	ConfigDir    string
	Reset        bool
	Seed         int64
	ProjectsMin  int
	ProjectsMax  int
	PlaybooksMin int
	PlaybooksMax int
	HostsMin     int
	HostsMax     int
	RunsMin      int
	RunsMax      int
	FailureRate  float64
}

func main() {
	var o options
	flag.StringVar(&o.DSN, "dsn", "strangsible-seed.db", "SQLite file path or Postgres DSN to seed")
	flag.StringVar(&o.ConfigDir, "config-dir", "", "write matching server.yml/project.yml/.strangsible.yml files here (needed to run the server)")
	flag.BoolVar(&o.Reset, "reset", false, "delete an existing SQLite file before seeding (not supported for Postgres)")
	flag.Int64Var(&o.Seed, "seed", 1, "random seed; the same seed reproduces the same dataset")
	flag.IntVar(&o.ProjectsMin, "projects-min", 15, "minimum projects")
	flag.IntVar(&o.ProjectsMax, "projects-max", 30, "maximum projects")
	flag.IntVar(&o.PlaybooksMin, "playbooks-min", 1, "minimum playbooks per project")
	flag.IntVar(&o.PlaybooksMax, "playbooks-max", 5, "maximum playbooks per project")
	flag.IntVar(&o.HostsMin, "hosts-min", 5, "minimum hosts per project")
	flag.IntVar(&o.HostsMax, "hosts-max", 1000, "maximum hosts per project")
	flag.IntVar(&o.RunsMin, "runs-min", 2, "minimum past runs per playbook")
	flag.IntVar(&o.RunsMax, "runs-max", 5, "maximum past runs per playbook")
	flag.Float64Var(&o.FailureRate, "failure-rate", 0.25, "probability that a past run fails (0-1)")
	flag.Parse()

	if err := seed(context.Background(), o); err != nil {
		log.Fatal(err)
	}
}

func (o options) validate() error {
	for name, pair := range map[string][2]int{
		"projects":  {o.ProjectsMin, o.ProjectsMax},
		"playbooks": {o.PlaybooksMin, o.PlaybooksMax},
		"hosts":     {o.HostsMin, o.HostsMax},
		"runs":      {o.RunsMin, o.RunsMax},
	} {
		if pair[0] < 1 || pair[0] > pair[1] {
			return fmt.Errorf("%s range invalid: min=%d max=%d", name, pair[0], pair[1])
		}
	}
	if o.FailureRate < 0 || o.FailureRate > 1 {
		return fmt.Errorf("failure-rate must be between 0 and 1, got %v", o.FailureRate)
	}
	if strings.TrimSpace(o.DSN) == "" {
		return errors.New("dsn is required")
	}
	if o.Reset {
		if isPostgres(o.DSN) {
			return errors.New("-reset only supports SQLite files; create an empty PostgreSQL database instead")
		}
		if _, ok := sqlitePath(o.DSN); !ok {
			return fmt.Errorf("-reset cannot resolve a file path from DSN %q", o.DSN)
		}
	}
	return nil
}

// projectSpec is the plan for one project: its config plus the host
// names that appear in its playbook recaps.
type projectSpec struct {
	Name       string
	Path       string
	WorkingDir string
	Playbooks  []playbookSpec
	Hosts      []string
}

type playbookSpec struct {
	Name      string
	File      string
	Inventory string
}

var playbookNames = []string{"web", "database", "base", "hardening", "observability"}

func playbookName(i int) string {
	if i < len(playbookNames) {
		return playbookNames[i]
	}
	return fmt.Sprintf("playbook-%d", i+1)
}

// seedUser is a local UI account. Its password is always its own login, which
// keeps the test credentials easy to remember. Roles are the permission
// levels stored with the account; an empty list falls back to the configured
// default role.
type seedUser struct {
	Name  string
	Roles []string
}

// usersFor builds the three accounts. There is no per-project access
// control, so the accounts carry no grants; the admin account gets the admin
// role so it can manage resources when role settings are configured.
func usersFor() []seedUser {
	return []seedUser{
		{Name: "admin", Roles: []string{"admin"}},
		{Name: "one"},
		{Name: "two"},
	}
}

// plan builds the whole dataset shape without touching the database. It is
// deterministic for a given seed, which makes the generator reproducible and
// its shape easy to test.
func plan(o options) []projectSpec {
	//nolint:gosec // deterministic test data, not security-sensitive
	rng := rand.New(rand.NewSource(o.Seed))
	var specs []projectSpec
	total := between(rng, o.ProjectsMin, o.ProjectsMax)
	for i := 0; i < total; i++ {
		name := fmt.Sprintf("c%02d", i+1)
		pbCount := between(rng, o.PlaybooksMin, o.PlaybooksMax)
		playbooks := make([]playbookSpec, 0, pbCount)
		for j := 0; j < pbCount; j++ {
			pbName := playbookName(j)
			playbooks = append(playbooks, playbookSpec{
				Name:      pbName,
				File:      "playbooks/" + pbName + ".yml",
				Inventory: "inventory/" + name + ".ini",
			})
		}
		specs = append(specs, projectSpec{
			Name:       name,
			Path:       "/srv/ansible/" + name,
			WorkingDir: "/srv/ansible/" + name,
			Playbooks:  playbooks,
			Hosts:      makeHosts(name, hostCount(rng, o.HostsMin, o.HostsMax)),
		})
	}
	// Keep both ends of the requested range present in every generated
	// dataset, so load tests always get at least one tiny and one large
	// project.
	specs[0].Hosts = makeHosts(specs[0].Name, o.HostsMin)
	last := specs[len(specs)-1]
	last.Hosts = makeHosts(last.Name, o.HostsMax)
	specs[len(specs)-1] = last
	return specs
}

func makeHosts(project string, count int) []string {
	hosts := make([]string, count)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("%s-h%04d", project, i+1)
	}
	return hosts
}

// hostCount biases towards smaller projects but can reach any value in
// [min, max], including the extremes.
func hostCount(rng *rand.Rand, min, max int) int {
	span := max - min
	if span <= 0 {
		return min
	}
	var lo, hi int
	switch roll := rng.Float64(); {
	case roll < 0.4:
		lo, hi = 0, 1
	case roll < 0.7:
		lo, hi = 1, 4
	case roll < 0.9:
		lo, hi = 4, 7
	default:
		lo, hi = 7, 10
	}
	low := min + span*lo/10
	high := min + span*hi/10
	if low > high {
		low = high
	}
	if high > max {
		high = max
	}
	return between(rng, low, high)
}

func between(rng *rand.Rand, lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + rng.Intn(hi-lo+1)
}

func seed(ctx context.Context, o options) error {
	if err := o.validate(); err != nil {
		return err
	}
	if err := prepareSQLite(o); err != nil {
		return err
	}

	d, err := store.Open(ctx, o.DSN)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			log.Printf("close store: %v", err)
		}
	}()

	if err := requireEmpty(ctx, d); err != nil {
		return err
	}
	specs := plan(o)
	if err := d.SyncProjects(ctx, seedTargets(specs)); err != nil {
		return fmt.Errorf("sync projects: %w", err)
	}
	log.Printf("created %d projects", len(specs))
	if o.ConfigDir != "" {
		if err := writeConfig(o, specs); err != nil {
			return err
		}
		log.Printf("wrote config for %d projects to %s", len(specs), o.ConfigDir)
	}
	if err := seedUsers(ctx, d); err != nil {
		return err
	}
	log.Printf("created 3 users (password = login)")

	//nolint:gosec // deterministic test data, not security-sensitive
	rng := rand.New(rand.NewSource(o.Seed + 1))
	runs, failed, hostRunRows, err := generateRuns(ctx, d, o, specs, rng)
	if err != nil {
		return err
	}

	allRuns, err := d.ListRuns(ctx, 0)
	if err != nil {
		return fmt.Errorf("count runs: %w", err)
	}
	allHosts, err := d.ListHosts(ctx)
	if err != nil {
		return fmt.Errorf("count hosts: %w", err)
	}
	log.Printf("done: %d runs (%d failed, %d host recap rows), %d distinct hosts; dsn=%s seed=%d",
		len(allRuns), failed, hostRunRows, len(allHosts), o.DSN, o.Seed)
	if runs != len(allRuns) {
		log.Printf("note: %d seeded runs, %d stored runs", runs, len(allRuns))
	}
	return nil
}

// prepareSQLite removes the old database on -reset, or makes sure the parent
// directory exists before opening a fresh one.
func prepareSQLite(o options) error {
	if o.Reset {
		path, _ := sqlitePath(o.DSN)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %q: %w", path, err)
		}
		return nil
	}
	if path, ok := sqlitePath(o.DSN); ok {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
	}
	return nil
}

// seedTargets converts the planned projects into the config shape used by
// SyncProjects, which creates both projects and their playbooks.
func seedTargets(specs []projectSpec) []cfg.ProjectConfig {
	projects := make([]cfg.ProjectConfig, 0, len(specs))
	for _, project := range specs {
		pbs := make([]cfg.PlaybookConfig, 0, len(project.Playbooks))
		for _, pb := range project.Playbooks {
			pbs = append(pbs, cfg.PlaybookConfig{
				Name:        pb.Name,
				ProjectName: project.Name,
				ProjectPath: project.Path,
				Playbook:    pb.File,
				Inventory:   pb.Inventory,
				WorkingDir:  project.WorkingDir,
			})
		}
		projects = append(projects, cfg.ProjectConfig{
			Name: project.Name, Path: project.Path,
			WorkingDir: project.WorkingDir, Playbooks: pbs,
		})
	}
	return projects
}

// generateRuns writes the seeded runs and returns the total, failed and
// host-recap counts for the final log line.
func generateRuns(ctx context.Context, d *store.DB, o options, specs []projectSpec, rng *rand.Rand) (runs, failed, hostRunRows int, err error) {
	now := time.Now().UTC()
	for projectIdx, project := range specs {
		for pbIdx, pb := range project.Playbooks {
			for runIdx := 0; runIdx < between(rng, o.RunsMin, o.RunsMax); runIdx++ {
				// The newest run of each playbook sees every host, so every
				// generated host has run history. Older runs see a subset.
				runHosts := pickHosts(rng, project.Hosts, runIdx == 0)
				// Force one failing run overall, then apply the random rate.
				fail := projectIdx == 0 && pbIdx == 0 && runIdx == 0 ||
					rng.Float64() < o.FailureRate
				started := now.Add(-time.Duration(runIdx)*24*time.Hour - time.Duration(rng.Intn(12))*time.Hour)
				finished := started.Add(time.Duration(5+rng.Intn(120)) * time.Second)
				if e := saveRun(ctx, d, rng, project, pb, projectIdx, runHosts, fail, started, finished); e != nil {
					return 0, 0, 0, fmt.Errorf("seed run %s/%s: %w", project.Name, pb.Name, e)
				}
				runs++
				hostRunRows += len(runHosts)
				if fail {
					failed++
				}
			}
		}
	}
	return runs, failed, hostRunRows, nil
}

// seedUsers creates the local UI accounts.
func seedUsers(ctx context.Context, d *store.DB) error {
	for _, u := range usersFor() {
		hash, err := auth.HashPassword(u.Name) // password == login
		if err != nil {
			return fmt.Errorf("hash password for user %q: %w", u.Name, err)
		}
		if err := d.Users().CreateUser(ctx, u.Name, hash, u.Roles...); err != nil {
			return fmt.Errorf("create user %q: %w", u.Name, err)
		}
	}
	return nil
}

func requireEmpty(ctx context.Context, d *store.DB) error {
	users, err := d.Users().Count(ctx)
	if err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if users > 0 {
		return fmt.Errorf("database already has %d users; use a fresh database or -reset with SQLite", users)
	}
	runs, err := d.ListRuns(ctx, 1)
	if err != nil {
		return fmt.Errorf("list runs: %w", err)
	}
	if len(runs) > 0 {
		return errors.New("database already has runs; use a fresh database or -reset with SQLite")
	}
	hosts, err := d.ListHosts(ctx)
	if err != nil {
		return fmt.Errorf("list hosts: %w", err)
	}
	if len(hosts) > 0 {
		return errors.New("database already has hosts; use a fresh database or -reset with SQLite")
	}
	return nil
}

func pickHosts(rng *rand.Rand, hosts []string, all bool) []string {
	if all {
		return append([]string(nil), hosts...)
	}
	n := len(hosts) / between(rng, 3, 10)
	if n < 1 {
		n = 1
	}
	order := rng.Perm(len(hosts))[:n]
	chosen := make([]string, 0, n)
	for _, i := range order {
		chosen = append(chosen, hosts[i])
	}
	return chosen
}

func saveRun(
	ctx context.Context,
	d *store.DB,
	rng *rand.Rand,
	project projectSpec,
	pb playbookSpec,
	projectIdx int,
	hosts []string,
	fail bool,
	started, finished time.Time,
) error {
	failedHosts := 0
	if fail {
		failedHosts = len(hosts) / 10
		if failedHosts < 1 {
			failedHosts = 1
		}
	}
	changedHosts := 0
	hostRuns := make([]store.HostRunRecord, 0, len(hosts))
	facts := map[string]json.RawMessage{}
	tasks := make([]store.TaskStateRecord, 0, len(hosts))
	for i, host := range hosts {
		status := "ok"
		counters := store.TaskCounters{Ok: 6 + rng.Intn(6), Skipped: rng.Intn(3)}
		switch {
		case i < failedHosts:
			status = "failed"
			counters.Failed = 1 + rng.Intn(3)
			tasks = append(tasks, store.TaskStateRecord{
				Project: project.Name, Host: host, Task: "Apply configuration", Status: "failed",
				LastError: "task failed: see playbook output", LastRunAt: finished,
			})
		case rng.Float64() < 0.3:
			status = "changed"
			counters.Changed = 1 + rng.Intn(3)
			changedHosts++
		}
		if status != "failed" && rng.Float64() < 0.25 {
			taskStatus, diff := "ok", ""
			if status == "changed" {
				taskStatus, diff = "changed", "+ configuration updated"
			}
			tasks = append(tasks, store.TaskStateRecord{
				Project: project.Name, Host: host, Task: "Apply configuration",
				Status: taskStatus, LastDiff: diff, LastRunAt: finished,
			})
		}
		hostRuns = append(hostRuns, store.HostRunRecord{
			Project: project.Name, Host: host, Status: status, TaskCounters: counters,
		})
		if rng.Float64() < 0.3 {
			family := "Debian"
			if rng.Intn(2) == 0 {
				family = "RedHat"
			}
			ip := fmt.Sprintf("10.%d.%d.%d", 20+projectIdx%200, 1+i%250, 1+i%250)
			facts[host] = json.RawMessage(fmt.Sprintf(
				`{"ansible_hostname":%q,"ansible_os_family":%q,"ansible_default_ipv4":{"address":%q}}`,
				host, family, ip))
		}
	}

	exitCode := 0
	if fail {
		exitCode = 2
	}
	run := store.RunRecord{
		Project: project.Name, Playbook: pb.Name, Inventory: pb.Inventory,
		StartedAt: started, FinishedAt: finished,
		DurationMS: finished.Sub(started).Milliseconds(), ExitCode: exitCode,
		Success: !fail, Hosts: len(hosts), ChangedHosts: changedHosts,
		FailedHosts: failedHosts,
		State:       store.RunStateCompleted,
	}
	return d.SaveRun(ctx, store.RunInput{Run: run, Hosts: hostRuns, Tasks: tasks, Facts: facts})
}

// writeConfig emits the YAML files the server needs to see the seeded data.
// Names and playbooks mirror the database rows exactly: SyncProjects (run
// at server startup) treats project.yml as authoritative and would delete
// any seeded project missing from it.
func writeConfig(o options, specs []projectSpec) error {
	// Drop projects left by a previous generation, but leave anything else in
	// the directory untouched.
	if err := os.RemoveAll(filepath.Join(o.ConfigDir, "projects")); err != nil {
		return fmt.Errorf("clear generated projects: %w", err)
	}

	var project strings.Builder
	project.WriteString("# Generated by `go run ./tests/seed`; do not edit by hand.\n")
	project.WriteString("# Names mirror the rows seeded into the database.\n")
	project.WriteString("projects:\n")
	for _, c := range specs {
		fmt.Fprintf(&project, "  - name: %s\n    path: projects/%s\n", c.Name, c.Name)
	}
	if err := writeFile(filepath.Join(o.ConfigDir, "project.yml"), project.String()); err != nil {
		return err
	}

	var server strings.Builder
	server.WriteString("# Generated by `go run ./tests/seed`; do not edit by hand.\n")
	server.WriteString("listen_addr: \":8080\"\n")
	server.WriteString("log_level: info\n")
	// An empty schedule would fall back to @every 15m and start real runs.
	server.WriteString("# Effectively never run a playbook: keep the seeded history as-is.\n")
	server.WriteString("schedule: \"@every 87600h\"\n")
	server.WriteString("workers: 1\n")
	server.WriteString("database:\n")
	fmt.Fprintf(&server, "  dsn: %s\n", strconv.Quote(o.DSN))
	// encryption.key is required in server.yml; the seeded data holds no
	// secrets or SSH keys, so a fixed development key is enough to make the
	// generated config loadable.
	server.WriteString("encryption:\n")
	server.WriteString("  key: RvqhTgfr7wvM1hvh3GEG8gUr8nBMdYCsxTndUXidwkw=\n")
	if err := writeFile(filepath.Join(o.ConfigDir, "server.yml"), server.String()); err != nil {
		return err
	}

	for _, c := range specs {
		dir := filepath.Join(o.ConfigDir, "projects", c.Name)
		var project strings.Builder
		project.WriteString("# Generated by `go run ./tests/seed`; do not edit by hand.\n")
		project.WriteString("schedule: \"@every 87600h\"\n")
		project.WriteString("playbooks:\n")
		for _, pb := range c.Playbooks {
			fmt.Fprintf(&project, "  - name: %s\n    playbook: %s\n    inventory: %s\n",
				pb.Name, pb.File, pb.Inventory)
			playbook := "# Generated by `go run ./tests/seed`; no-op playbook.\n" +
				"- hosts: all\n  gather_facts: false\n  tasks:\n" +
				"    - name: seeded test project\n      ansible.builtin.debug:\n" +
				"        msg: seeded test project\n"
			if err := writeFile(filepath.Join(dir, pb.File), playbook); err != nil {
				return err
			}
		}
		if err := writeFile(filepath.Join(dir, ".strangsible.yml"), project.String()); err != nil {
			return err
		}
		var inv strings.Builder
		inv.WriteString("# Generated by `go run ./tests/seed`; do not edit by hand.\n[all]\n")
		for _, h := range c.Hosts {
			fmt.Fprintf(&inv, "%s\n", h)
		}
		if err := writeFile(filepath.Join(dir, "inventory", c.Name+".ini"), inv.String()); err != nil {
			return err
		}
	}
	return nil
}

func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func isPostgres(dsn string) bool {
	s := strings.ToLower(strings.TrimSpace(dsn))
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

func sqlitePath(dsn string) (string, bool) {
	s := strings.TrimSpace(dsn)
	if isPostgres(s) {
		return "", false
	}
	for _, prefix := range []string{"sqlite3://", "sqlite://", "file:"} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			s = s[len(prefix):]
			break
		}
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[:i] // drop SQLite URI parameters (e.g. ?mode=rwc)
	}
	if s == "" {
		return "", false
	}
	return s, true
}
