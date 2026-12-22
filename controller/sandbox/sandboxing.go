// Package sandboxing builds and applies Landlock policies pinning each worker to
// one project: reads limited to its files, writes only to a private scratch dir.
package sandboxing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/kakwa/strangsible/config"
	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// Rule modes. "ro" grants read access without execute, "exec" grants read
// and execute, and "rw" grants read, write and execute.
const (
	ModeRO   = "ro"
	ModeExec = "exec"
	ModeRW   = "rw"
)

// Rule kinds. Landlock needs different rules for file hierarchies and
// directories; the builder records the kind so Apply need not stat paths later.
const (
	KindDir  = "dir"
	KindFile = "file"
)

// Rule is one path allowed by a sandbox. ResolveUnix covers pathname unix
// sockets; Refer allows renames and links inside the scratch tree.
type Rule struct {
	Path          string `json:"path"`
	Mode          string `json:"mode"`
	Kind          string `json:"kind"`
	IgnoreMissing bool   `json:"ignore_missing,omitempty"`
	ResolveUnix   bool   `json:"resolve_unix,omitempty"`
	Refer         bool   `json:"refer,omitempty"`
}

// Manifest is the policy handed to a worker at startup: the master writes it
// to a file in its private temp dir; the worker reads it before applying Landlock.
type Manifest struct {
	Project string            `json:"project"`
	Rules   []Rule            `json:"rules"`
	Env     map[string]string `json:"env,omitempty"`
}

// ReadFile loads a manifest written by the master.
func ReadFile(path string) (Manifest, error) {
	var m Manifest
	//nolint:gosec // G304: path is the manifest file the master passes to the worker
	data, err := os.ReadFile(path)
	if err != nil {
		return m, fmt.Errorf("read sandbox manifest %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("parse sandbox manifest %q: %w", path, err)
	}
	if m.Project == "" {
		return m, fmt.Errorf("sandbox manifest %q has no project", path)
	}
	return m, nil
}

// WriteFile writes a manifest for the worker process.
func (m Manifest) WriteFile(path string) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// SetEnv applies the environment a sandbox needs before SSH managers and the
// interpreter initialize, redirecting Ansible temp files, cache and HOME into scratch.
func SetEnv(env map[string]string) {
	for k, v := range env {
		_ = os.Setenv(k, v)
	}
}

// KernelSupported reports whether the running kernel lists landlock in its
// LSMs. It is used only to warn when a requested sandbox is not enforced.
func KernelSupported() bool {
	data, err := os.ReadFile("/sys/kernel/security/lsm")
	return err == nil && strings.Contains(string(data), "landlock")
}

// Apply restricts the current process to m using Landlock. It must be called
// once, before any playbook runs; Landlock restrictions cannot be undone.
func Apply(m Manifest) error {
	rules := make([]landlock.Rule, 0, len(m.Rules))
	for _, r := range m.Rules {
		if r.IgnoreMissing {
			if _, err := os.Stat(r.Path); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		var rule landlock.FSRule
		switch r.Mode {
		case ModeRO:
			// Read without execute: hierarchies stay readable but nothing under them
			// runs; execution is granted per binary by the "exec" rules only.
			if r.Kind == KindDir {
				rule = landlock.PathAccess(ll.AccessFSReadFile|ll.AccessFSReadDir, r.Path)
			} else {
				rule = landlock.PathAccess(ll.AccessFSReadFile, r.Path)
			}
		case ModeExec:
			if r.Kind == KindDir {
				rule = landlock.PathAccess(ll.AccessFSReadFile|ll.AccessFSReadDir|ll.AccessFSExecute, r.Path)
			} else {
				rule = landlock.PathAccess(ll.AccessFSReadFile|ll.AccessFSExecute, r.Path)
			}
		case ModeRW:
			// Scratch stays executable so Ansible can run temp module scripts
			// there; single writable files get the file-only set.
			if r.Kind == KindDir {
				rule = landlock.RWDirs(r.Path)
			} else {
				rule = landlock.PathAccess(ll.AccessFSReadFile|ll.AccessFSWriteFile|ll.AccessFSExecute, r.Path)
			}
		default:
			return fmt.Errorf("unknown sandbox rule mode %q for %q", r.Mode, r.Path)
		}
		if r.ResolveUnix {
			rule = rule.WithResolveUnix()
		}
		if r.Refer {
			rule = rule.WithRefer()
		}
		rules = append(rules, rule)
	}
	return landlock.V5.BestEffort().RestrictPaths(rules...)
}

// Build creates one base manifest per project; the master adds scratch and
// socket rules per worker slot. A local SQLite dsn is made writable too.
func Build(conf cfg.SandboxConfig, projects []cfg.ProjectConfig, serverPath, projectPath, dsn string) (map[string]Manifest, error) {
	if !conf.IsEnabled() {
		return nil, nil
	}
	serverAbs, err := filepath.Abs(serverPath)
	if err != nil {
		return nil, err
	}
	projectAbs, err := filepath.Abs(projectPath)
	if err != nil {
		return nil, err
	}
	dbFile, err := dsnFilePath(dsn)
	if err != nil {
		return nil, err
	}
	read := defaultReadPaths()
	exec := defaultExecPaths()

	out := make(map[string]Manifest, len(projects))
	for _, t := range projects {
		out[t.Name] = buildManifest(conf, t, projects, serverAbs, projectAbs, dbFile, read, exec)
	}
	return out, nil
}

// dsnFilePath resolves a DSN to the absolute path of a local SQLite file, or
// "" for non-file DSNs; it accepts bare paths, file: URIs and sqlite:// prefixes.
func dsnFilePath(dsn string) (string, error) {
	s := strings.TrimSpace(dsn)
	if s == "" {
		return "", nil
	}
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		return "", nil
	case strings.HasPrefix(lower, "sqlite3://"):
		s = strings.TrimPrefix(s, "sqlite3://")
	case strings.HasPrefix(lower, "sqlite://"):
		s = strings.TrimPrefix(s, "sqlite://")
	}
	var path string
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("parse database DSN %q: %w", dsn, err)
		}
		path = u.Path
	} else {
		// A bare path may carry driver query parameters (for example the
		// foreign-key pragma); they are not part of the file name.
		if i := strings.IndexByte(s, '?'); i >= 0 {
			s = s[:i]
		}
		path = s
	}
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}

// manifestBuilder accumulates deduplicated rules for one project.
type manifestBuilder struct {
	manifest Manifest
	seen     map[string]bool
}

func (b *manifestBuilder) add(r Rule) {
	key := r.Path + "\x00" + r.Mode + "\x00" + r.Kind
	if !b.seen[key] {
		b.seen[key] = true
		b.manifest.Rules = append(b.manifest.Rules, r)
	}
}

func (b *manifestBuilder) addRO(path string) {
	p, kind, err := normalize(path, KindFile)
	if err != nil {
		return
	}
	b.add(Rule{Path: p, Mode: ModeRO, Kind: kind, IgnoreMissing: true})
}

func (b *manifestBuilder) addExec(path string) {
	p, kind, err := normalize(path, KindFile)
	if err != nil {
		return
	}
	// A missing binary must not break the worker: a default absent here is
	// harmless, and a missing configured binary fails where it matters.
	b.add(Rule{Path: p, Mode: ModeExec, Kind: kind, IgnoreMissing: true})
}

func (b *manifestBuilder) addRW(path string, roots ...string) {
	p, kind, err := normalize(path, KindFile)
	if err != nil || pathInsideAny(p, roots...) {
		// Never grant write access to the project itself: that is the
		// whole point of the sandbox.
		return
	}
	b.add(Rule{Path: p, Mode: ModeRW, Kind: kind})
}

func buildManifest(conf cfg.SandboxConfig, t cfg.ProjectConfig, projects []cfg.ProjectConfig, serverAbs, projectAbs, dbFile string, read, exec []string) Manifest {
	b := &manifestBuilder{
		manifest: Manifest{Project: t.Name},
		seen:     map[string]bool{},
	}
	for _, p := range read {
		b.addRO(p)
	}
	b.addRO(serverAbs)
	b.addRO(projectAbs)
	projectRoots := make([]string, 0, len(projects)*2)
	for _, proj := range projects {
		b.addRO(proj.Path)
		b.addRO(proj.WorkingDir)
		projectRoots = append(projectRoots, proj.Path, proj.WorkingDir)
	}
	for _, p := range conf.ReadAllow {
		b.addRO(p)
	}
	for _, p := range exec {
		b.addExec(p)
	}
	for _, p := range conf.ExecAllow {
		b.addExec(p)
	}
	for _, p := range existing([]string{"/dev/null", "/var/tmp", "/tmp", "/dev/shm"}) {
		b.addRW(p)
	}
	for _, p := range conf.WriteAllow {
		b.addRW(p, projectRoots...)
	}
	if dbFile != "" {
		// The worker opens the store itself: a local SQLite file needs read/write
		// on the file and its directory (journal/WAL); missing paths are ignored.
		if p, kind, err := normalize(dbFile, KindFile); err == nil {
			b.add(Rule{Path: p, Mode: ModeRW, Kind: kind, IgnoreMissing: true})
		}
		if d, kind, err := normalize(filepath.Dir(dbFile), KindDir); err == nil {
			b.add(Rule{Path: d, Mode: ModeRW, Kind: kind, IgnoreMissing: true})
		}
	}
	b.addSSHPaths(t)
	return b.manifest
}

func (b *manifestBuilder) addSSHPaths(t cfg.ProjectConfig) {
	for _, key := range t.SSHKeys {
		b.addRO(key.PrivateKeyFile)
	}
	for _, ca := range t.UserCAs {
		if ca.Internal != nil {
			b.addRO(ca.Internal.CAKeyFile)
		}
	}
	for _, hk := range t.HostCAs {
		b.addRO(hk.KnownHostsFile)
		for _, p := range hk.CAFiles {
			b.addRO(p)
		}
	}
}

// defaultReadPaths are hierarchies the Go/Python/Ansible runtime reads without
// executing anything under them; everything else under /etc stays denied.
func defaultReadPaths() []string {
	candidates := []string{
		"/usr",
		"/proc",
		"/etc/passwd",
		"/etc/group",
		"/etc/hosts",
		"/etc/resolv.conf",
		"/etc/nsswitch.conf",
		"/etc/services",
		"/etc/protocols",
		"/etc/localtime",
		"/etc/ld.so.cache",
		"/etc/ssl",
	}
	candidates = append(candidates, pythonSiteCustomizes()...)
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Dir(exe))
	}
	return existing(candidates)
}

// pythonSiteCustomizes returns the sitecustomize.py paths under /etc/pythonN.M/
// for any versioned python interpreter present on the system.
func pythonSiteCustomizes() []string {
	var out []string
	entries, err := os.ReadDir("/etc")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(name, "python3.") && allDigits(strings.TrimPrefix(name, "python3.")) {
			out = append(out, filepath.Join("/etc", name, "sitecustomize.py"))
		}
	}
	return out
}

// defaultExecPaths are the binaries the local Ansible machinery executes;
// playbook localhost commands and shebang interpreters need their own entries.
func defaultExecPaths() []string {
	candidates := []string{
		"/bin/sh",
		"/usr/bin/env",
		"/usr/sbin/ldconfig",
		"/usr/bin/ld",
		"/usr/sbin/ip",
		"/usr/sbin/ifconfig",
		"/usr/sbin/route",
	}
	candidates = append(candidates, pythonInterpreters()...)
	return existing(candidates)
}

// pythonInterpreters returns python3 and versioned python3.N[.N] binaries:
// discovery tries versioned candidates first, so the highest must be allowed.
func pythonInterpreters() []string {
	var out []string
	for _, dir := range []string{"/usr/local/bin", "/usr/bin"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				continue
			}
			if name == "python3" {
				out = append(out, filepath.Join(dir, name))
				continue
			}
			if strings.HasPrefix(name, "python3.") && allDigits(strings.TrimPrefix(name, "python3.")) {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	return out
}

// allDigits reports whether s is one or more dot-separated numeric parts
// (e.g. "14" or "14.1"), so python3.14 counts and python3.14-config does not.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// existing keeps the candidates that exist on this system, deduplicated.
func existing(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func normalize(path, fallbackKind string) (string, string, error) {
	if path == "" {
		return "", "", errors.New("empty path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	kind := fallbackKind
	if st, err := os.Stat(abs); err == nil {
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		if st.IsDir() {
			kind = KindDir
		}
	}
	return abs, kind, nil
}

func pathInsideAny(path string, roots ...string) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		rel, err := filepath.Rel(filepath.Clean(abs), path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
