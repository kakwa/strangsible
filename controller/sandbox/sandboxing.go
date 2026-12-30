// Package sandboxing builds and applies Landlock policies pinning each worker to
// one project: reads limited to its files, writes only to a private scratch dir.
package sandboxing

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/utils/sqlitedsn"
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
			access := landlock.AccessFSSet(ll.AccessFSReadFile)
			if r.Kind == KindDir {
				access |= ll.AccessFSReadDir
			}
			rule = landlock.PathAccess(access, r.Path)
		case ModeExec:
			access := landlock.AccessFSSet(ll.AccessFSReadFile | ll.AccessFSExecute)
			if r.Kind == KindDir {
				access |= ll.AccessFSReadDir
			}
			rule = landlock.PathAccess(access, r.Path)
		case ModeRW:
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
	dbFile, err := sqlitedsn.FilePath(dsn)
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

func (b *manifestBuilder) addPath(path, mode string, ignoreMissing bool, denyRoots ...string) {
	p, kind, err := normalize(path, KindFile)
	if err != nil || pathInsideAny(p, denyRoots...) {
		return
	}
	b.add(Rule{Path: p, Mode: mode, Kind: kind, IgnoreMissing: ignoreMissing})
}

func (b *manifestBuilder) addRO(path string)              { b.addPath(path, ModeRO, true) }
func (b *manifestBuilder) addExec(path string)            { b.addPath(path, ModeExec, true) }
func (b *manifestBuilder) addRW(path string, r ...string) { b.addPath(path, ModeRW, false, r...) }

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

// pythonEntries finds python3[.N] entries in dir (matching wantDir) and maps each via build.
func pythonEntries(dir string, wantDir, includeBare bool, build func(string) string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() != wantDir {
			continue
		}
		if (includeBare && name == "python3") ||
			(strings.HasPrefix(name, "python3.") && allDigits(strings.TrimPrefix(name, "python3."))) {
			out = append(out, build(name))
		}
	}
	return out
}

func pythonSiteCustomizes() []string {
	return pythonEntries("/etc", true, false, func(name string) string {
		return filepath.Join("/etc", name, "sitecustomize.py")
	})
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
	for _, dir := range []string{"/usr/local/bin", "/usr/bin"} {
		candidates = append(candidates, pythonEntries(dir, false, true, func(name string) string {
			return filepath.Join(dir, name)
		})...)
	}
	return existing(candidates)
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
