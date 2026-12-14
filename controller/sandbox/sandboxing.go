// Package sandboxing builds and applies Landlock policies for playbook workers.
//
// A sandboxed worker is pinned to one project: it may read that
// project's files and the system paths Ansible/Python need, but not its
// siblings' files or credentials. Execution is denied everywhere except on
// an explicit allow list, and writes are limited to a private scratch
// directory; the project checkout stays read-only.
//
// Landlock is Linux-only and depends on kernel support. A policy is applied
// with BestEffort, so an older kernel enforces as much of it as it can. On a
// kernel without Landlock at all the worker still runs, but without
// isolation; callers can report that through KernelSupported().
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
// directories; the builder records the kind so Apply does not have to stat
// paths after the worker has already been restricted.
const (
	KindDir  = "dir"
	KindFile = "file"
)

// Rule is one path allowed by a sandbox. ResolveUnix is needed for pathname
// unix sockets such as the worker's API socket. Refer allows renames and
// links between directories inside the scratch tree.
type Rule struct {
	Path          string `json:"path"`
	Mode          string `json:"mode"`
	Kind          string `json:"kind"`
	IgnoreMissing bool   `json:"ignore_missing,omitempty"`
	ResolveUnix   bool   `json:"resolve_unix,omitempty"`
	Refer         bool   `json:"refer,omitempty"`
}

// Manifest is the policy handed to a worker at startup. The master writes it
// to a file in its private temp directory; the worker reads it before
// applying Landlock.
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
// embedded Python interpreter are initialized. Ansible's temporary files,
// cache and HOME are redirected into the worker's private scratch directory.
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
			// Read without execute: the hierarchies stay readable, but
			// nothing under them may run. Execution is granted per binary
			// by the "exec" rules only. Directory access rights are
			// rejected by the kernel on regular files, so files get the
			// file-only set.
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
			// Scratch stays fully executable: Ansible writes temporary
			// module scripts there and runs them. A single writable file
			// gets the file-only set: directory rights are rejected by
			// the kernel on non-directory paths (RWFiles would fail).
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

// Build creates one base manifest per project. The master adds a scratch
// directory and socket rules for each worker slot before writing them out.
// dsn is the configured database DSN: when it addresses a local SQLite file,
// the file and its directory are made writable in every manifest, because a
// worker opens the store itself before it can run a playbook.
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

// dsnFilePath resolves a database DSN to the absolute path of a local SQLite
// file, or "" when the DSN does not address a local file (for example a
// PostgreSQL URL). It accepts the same shapes the store opens: a bare path,
// a file: URI, and a sqlite:// or sqlite3:// prefix in front of either.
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
	// A missing binary must not break the worker: a default that is absent
	// on this system is harmless, and a missing configured binary is a
	// playbook problem that fails where it matters.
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
	if _, err := os.Stat("/dev/null"); err == nil {
		b.addRW("/dev/null")
	}
	if _, err := os.Stat("/var/tmp"); err == nil {
		b.addRW("/var/tmp")
	}
	if _, err := os.Stat("/tmp"); err == nil {
		b.addRW("/tmp")
	}
	if _, err := os.Stat("/dev/shm"); err == nil {
		b.addRW("/dev/shm")
	}
	for _, p := range conf.WriteAllow {
		b.addRW(p, projectRoots...)
	}
	if dbFile != "" {
		// The worker opens the store itself; a local SQLite database needs
		// read/write on the file and on its directory, where SQLite keeps
		// its journal and WAL files. Both rules ignore a missing path: on a
		// fresh database a worker may apply the sandbox before the file
		// exists, and the directory rule is what lets it create the file.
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

// addSSHPaths grants read access to the credential material used by a
// playbook's SSH manager. Host-key trust decisions live in the database and
// need no filesystem rules.
func (b *manifestBuilder) addSSHPaths(t cfg.ProjectConfig) {
	for _, pb := range t.Playbooks {
		// Credential and certificate material can live outside the
		// project; workers need read access to sign with it.
		b.addRO(pb.Options.SSH.PrivateKeyFile)
		if cert := pb.Options.SSH.Certificate; cert != nil {
			for _, p := range []string{
				cert.Internal.CAKeyFile,
				cert.Vault.CACertFile,
				cert.Vault.RoleIDFile,
				cert.Vault.SecretIDFile,
			} {
				b.addRO(p)
			}
		}
	}
}

// defaultReadPaths are the hierarchies the Go/Python/Ansible runtime needs
// to read without being able to execute anything under them. /usr carries
// the interpreters, libraries and Ansible itself; the limited /etc set
// carries what local name, service, time and privilege resolution needs.
// Everything else under /etc stays denied.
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

// defaultExecPaths are the binaries the local Ansible machinery itself
// executes: the /bin/sh wrapper for local tasks, env, the linker, network
// setup tools and the python3 interpreters. Commands that playbooks run on
// localhost need their own entries in the configuration's exec allow list,
// and so do the interpreters of scripts they invoke through a shebang.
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

// pythonInterpreters returns the python3 binaries interpreter discovery may
// exec: python3 itself and any versioned interpreter (python3.N[.N]) the
// system ships. Ansible's default interpreter discovery tries the versioned
// candidates first, so a machine's highest interpreter must be allowed even
// though /usr/bin/python3 points at another one.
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
