package cfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/utils/sshkey"
	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// Config holds all runtime configuration for strangsible.
type Config struct {
	Server   ServerConfig
	Projects []ProjectConfig
	Warnings []string
}

// Project returns the project with the given name.
// FIXME use map[<NAME>]?
func (c Config) Project(name string) (ProjectConfig, bool) {
	for _, t := range c.Projects {
		if t.Name == name {
			return t, true
		}
	}
	return ProjectConfig{}, false
}

// Base struct to map project.yml into go.
type ProjectInventory struct {
	Projects []ProjectSpec    `yaml:"projects"`
	SSH      ProjectSSHConfig `yaml:"ssh,omitempty"`
}

// Enum to define policy regarding how shared and local/per project settings are mixed.
type MergeMode string

const (
	MergeModeMerge    MergeMode = "merge"
	MergeModeOverride MergeMode = "override"
)

func (m MergeMode) Valid() bool {
	return m == "" || m == MergeModeMerge || m == MergeModeOverride
}

func (m MergeMode) OrDefault() MergeMode {
	if m == "" {
		return MergeModeMerge
	}
	return m
}

// SSHMergeModes: merge mode policy per ssh category.
type SSHMergeModes struct {
	KnownHostKeys MergeMode `yaml:"known_host_keys,omitempty"`
	StaticKeys    MergeMode `yaml:"static_keys,omitempty"`
	UserCAs       MergeMode `yaml:"user_cas,omitempty"`
	HostCAs       MergeMode `yaml:"host_cas,omitempty"`
}

// ProjectSSHConfig holds all the SSH settings for git sync & hosts authentication
type ProjectSSHConfig struct {
	Modes         SSHMergeModes        `yaml:"modes,omitempty"`
	KnownHostKeys []GitHostKeySpec     `yaml:"known_host_keys,omitempty"`
	StaticKeys    []SSHKeySpec         `yaml:"static_keys,omitempty"`
	UserCAs       []SSHCertificateSpec `yaml:"user_cas,omitempty"`
	HostCAs       []SSHHostKeySpec     `yaml:"host_cas,omitempty"`
}

// UnmarshalYAML accepts the `projects` list plus the legacy `collections` and `targets` lists.
func (c *ProjectInventory) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		Projects    []ProjectSpec    `yaml:"projects"`
		Collections []ProjectSpec    `yaml:"collections"`
		Targets     []ProjectSpec    `yaml:"targets"`
		SSH         ProjectSSHConfig `yaml:"ssh"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	if len(raw.Projects) > 0 && (len(raw.Collections) > 0 || len(raw.Targets) > 0) {
		return errors.New("project: use either projects, collections or targets, not a combination")
	}
	if len(raw.Collections) > 0 && len(raw.Targets) > 0 {
		return errors.New("project: use either collections or targets, not both")
	}
	c.Projects = raw.Projects
	if len(raw.Collections) > 0 {
		c.Projects = append(c.Projects, raw.Collections...)
	}
	if len(raw.Targets) > 0 {
		c.Projects = append(c.Projects, raw.Targets...)
	}
	c.SSH = raw.SSH
	return nil
}

// ProjectSpec is one project.yml entry. It points at the directory of an
// Ansible project, which must contain a .strangsible.yml with named playbooks.
type ProjectSpec struct {
	Name        string            `yaml:"name"`
	Path        string            `yaml:"path"`
	Git         GitConfig         `yaml:"git,omitempty"`
	Retention   RetentionConfig   `yaml:"retention,omitempty"`
	HostCleanup HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	Vars        map[string]string `yaml:"vars,omitempty"`
	SSH         ProjectSSHConfig  `yaml:"ssh,omitempty"`
	Roles       map[string]string `yaml:"roles,omitempty"`
}

// SSHKeySpec is one private key in project.yml.
type SSHKeySpec struct {
	Name           string `yaml:"name"`
	PrivateKey     string `yaml:"private_key,omitempty"`
	PrivateKeyFile string `yaml:"private_key_file,omitempty"`
	Passphrase     string `yaml:"passphrase,omitempty"`
}

// SSHCertificateSpec is one short-lived certificate authority in project.yml.
type SSHCertificateSpec struct {
	Name        string               `yaml:"name"`
	Backend     CertificateBackend   `yaml:"backend"`
	TTL         string               `yaml:"ttl,omitempty"`
	Principals  []string             `yaml:"principals,omitempty"`
	KeyIDPrefix string               `yaml:"key_id_prefix,omitempty"`
	Internal    *SSHCertInternalSpec `yaml:"internal,omitempty"`
}

// SSHCertInternalSpec configures signing with a local CA private key.
type SSHCertInternalSpec struct {
	CAKeyFile string `yaml:"ca_key_file"`
}

// SSHHostKeySpec is one host-key verification source in project.yml.
type SSHHostKeySpec struct {
	Name           string   `yaml:"name"`
	KnownHostsFile string   `yaml:"known_hosts_file,omitempty"`
	CAFiles        []string `yaml:"ca_files,omitempty"`
}

// GitConfig describes a project's upstream git repository.
type GitConfig struct {
	URL            string           `yaml:"url,omitempty"`
	Ref            string           `yaml:"ref,omitempty"`
	Branch         string           `yaml:"branch,omitempty"`
	Token          string           `yaml:"token,omitempty"`
	SSHKey         string           `yaml:"ssh_key,omitempty"`
	HostKeyPolicy  HostKeyPolicy    `yaml:"host_key_policy,omitempty"`
	KnownHostsFile string           `yaml:"known_hosts_file,omitempty"`
	CAFiles        []string         `yaml:"ca_files,omitempty"`
	HostKeys       []GitHostKeySpec `yaml:"host_keys,omitempty"`
	SyncInterval   time.Duration    `yaml:"sync_interval,omitempty"`
	SubmodulesSync bool             `yaml:"submodules_sync,omitempty"`
}

// GitHostKeySpec is one host key of a project's git server.
type GitHostKeySpec struct {
	Host      string `yaml:"host"`
	PublicKey string `yaml:"public_key"`
}

// IsSet reports whether the project has an upstream repository configured.
func (g GitConfig) IsSet() bool { return g.URL != "" }

// EffectiveRef returns the ref the checkout is pinned to: Ref when set,
// otherwise Branch.
func (g GitConfig) EffectiveRef() string {
	if g.Ref != "" {
		return g.Ref
	}
	return g.Branch
}

// validateKnownHostKeys checks the inventory's git host keys.
func validateKnownHostKeys(sshConfig *ProjectSSHConfig) error {
	for i, key := range sshConfig.KnownHostKeys {
		where := fmt.Sprintf("project: ssh.known_host_keys[%d]", i)
		if key.Host == "" {
			return errors.New(where + " needs a host")
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey)); err != nil {
			return fmt.Errorf("%s: parse public key: %w", where, err)
		}
	}
	return nil
}

// mergeUnique appends shared entries whose dedup key the project does not declare.
func mergeUnique[T any](items, shared []T, mode MergeMode, field string, key func(T) string) ([]T, error) {
	if !mode.Valid() {
		return nil, fmt.Errorf("unknown ssh.modes.%s %q (want %q or %q)", field, mode, MergeModeMerge, MergeModeOverride)
	}
	if mode.OrDefault() == MergeModeOverride || len(shared) == 0 {
		return items, nil
	}
	out := make([]T, len(items), len(items)+len(shared))
	copy(out, items)
	seen := make(map[string]struct{}, len(out))
	for _, item := range out {
		seen[key(item)] = struct{}{}
	}
	for _, item := range shared {
		id := key(item)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

// gitHostKeyID is the dedup key of a git host key entry.
func gitHostKeyID(k GitHostKeySpec) string { return k.Host + "\x00" + k.PublicKey }

func readProject(path string) (ProjectInventory, error) {
	var project ProjectInventory
	if err := readYAML(path, &project); err != nil {
		return ProjectInventory{}, err
	}
	if len(project.Projects) == 0 {
		return ProjectInventory{}, fmt.Errorf("project %q: projects is required (non-empty list)", path)
	}
	return project, nil
}

// normalizeProjectSpecs checks the fields every loader needs.
func normalizeProjectSpecs(project *ProjectInventory) error {
	if err := validateKnownHostKeys(&project.SSH); err != nil {
		return err
	}
	seen := map[string]struct{}{}
	for i := range project.Projects {
		spec := &project.Projects[i]
		if spec.Name == "" {
			return errors.New("project: every project needs a name")
		}
		if _, dup := seen[spec.Name]; dup {
			return fmt.Errorf("project: duplicate project name %q", spec.Name)
		}
		seen[spec.Name] = struct{}{}
		if err := validateProjectVars(spec); err != nil {
			return err
		}
		if err := validateProjectRoles(spec); err != nil {
			return err
		}
	}
	return nil
}

// validateProjectRoles checks the roles map of one project entry.
func validateProjectRoles(spec *ProjectSpec) error {
	for group, raw := range spec.Roles {
		if _, err := auth.ParseRole(raw); err != nil {
			return fmt.Errorf("project: project %q: roles group %q: %w", spec.Name, group, err)
		}
	}
	return nil
}

// validateProjectVars checks one project.yml entry's vars.
func validateProjectVars(spec *ProjectSpec) error {
	for k := range spec.Vars {
		if k == "Name" || k == "Branch" {
			return fmt.Errorf("project: project %q: vars key %q is reserved (Name and Branch are built-in)", spec.Name, k)
		}
		if !validName(k) {
			return fmt.Errorf("project: project %q: invalid vars key %q (use letters, digits, '.', '_' or '-')", spec.Name, k)
		}
	}
	return nil
}

// resolveStaticKeys reads and validates a project's ssh.static_keys material.
func resolveStaticKeys(specs []SSHKeySpec, dir, label string) ([]SSHKeySpec, error) {
	out := make([]SSHKeySpec, 0, len(specs))
	seen := map[string]struct{}{}
	for i, spec := range specs {
		where := fmt.Sprintf("%s: ssh.static_keys[%d]", label, i)
		if spec.Name == "" {
			return nil, errors.New(where + " needs a name")
		}
		if _, dup := seen[spec.Name]; dup {
			return nil, fmt.Errorf("%s: duplicate ssh key name %q", where, spec.Name)
		}
		seen[spec.Name] = struct{}{}
		if (spec.PrivateKey == "") == (spec.PrivateKeyFile == "") {
			return nil, errors.New(where + " needs exactly one of private_key or private_key_file")
		}
		if spec.PrivateKeyFile != "" {
			path := spec.PrivateKeyFile
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			//nolint:gosec // G304: path is an operator-specified configuration file
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("%s: read private key: %w", where, err)
			}
			spec.PrivateKey = string(data)
			spec.PrivateKeyFile = path
		}
		out = append(out, spec)
	}
	// Parse after every entry has been checked so structural mistakes (such
	// as duplicate names) are reported before any key material error.
	for i, spec := range out {
		if _, err := sshkey.Parse([]byte(spec.PrivateKey), []byte(spec.Passphrase)); err != nil {
			return nil, fmt.Errorf("%s: ssh.static_keys[%d] (%q): %w", label, i, spec.Name, err)
		}
	}
	return out, nil
}

// resolveUserCAs validates one ssh.user_cas list.
func resolveUserCAs(specs []SSHCertificateSpec, dir, label, field string) ([]SSHCertificateSpec, error) {
	out := make([]SSHCertificateSpec, 0, len(specs))
	seen := map[string]struct{}{}
	for i, spec := range specs {
		where := fmt.Sprintf("%s: %s[%d]", label, field, i)
		if spec.Name == "" {
			return nil, errors.New(where + " needs a name")
		}
		if _, dup := seen[spec.Name]; dup {
			return nil, fmt.Errorf("%s: duplicate certificate name %q", where, spec.Name)
		}
		seen[spec.Name] = struct{}{}
		if !spec.Backend.Valid() {
			return nil, fmt.Errorf("%s: backend must be %q (got %q)",
				where, CertificateInternal, spec.Backend)
		}
		if spec.TTL == "" {
			spec.TTL = "10m"
		} else {
			ttl, err := time.ParseDuration(spec.TTL)
			if err != nil {
				return nil, fmt.Errorf("%s: ttl %q is not a duration: %w", where, spec.TTL, err)
			}
			if ttl < time.Minute || ttl > 24*time.Hour {
				return nil, fmt.Errorf("%s: ttl %q must be between 1m and 24h", where, spec.TTL)
			}
		}
		if spec.KeyIDPrefix == "" {
			spec.KeyIDPrefix = "strangsible"
		}

		if spec.Internal == nil || spec.Internal.CAKeyFile == "" {
			return nil, errors.New(where + ": internal requires internal.ca_key_file")
		}
		internal := *spec.Internal
		caKeyFile, err := resolveConfigPath(dir, where, "ca_key_file", internal.CAKeyFile)
		if err != nil {
			return nil, err
		}
		internal.CAKeyFile = caKeyFile
		spec.Internal = &internal
		out = append(out, spec)
	}
	return out, nil
}

func resolveHostCAsField(specs []SSHHostKeySpec, dir, label, field string) ([]SSHHostKeySpec, error) {
	out := make([]SSHHostKeySpec, 0, len(specs))
	seen := map[string]struct{}{}
	for i, spec := range specs {
		where := fmt.Sprintf("%s: %s[%d]", label, field, i)
		if spec.Name == "" {
			return nil, errors.New(where + " needs a name")
		}
		if _, dup := seen[spec.Name]; dup {
			return nil, fmt.Errorf("%s: duplicate host key name %q", where, spec.Name)
		}
		seen[spec.Name] = struct{}{}
		if spec.KnownHostsFile == "" && len(spec.CAFiles) == 0 {
			return nil, errors.New(where + " needs a known_hosts_file or ca_files")
		}
		if spec.KnownHostsFile != "" {
			path, err := resolveConfigPath(dir, where, "known_hosts_file", spec.KnownHostsFile)
			if err != nil {
				return nil, err
			}
			spec.KnownHostsFile = path
		}
		caFiles := make([]string, len(spec.CAFiles))
		for j, ca := range spec.CAFiles {
			path, err := resolveConfigPath(dir, where, "ca_files", ca)
			if err != nil {
				return nil, err
			}
			caFiles[j] = path
		}
		spec.CAFiles = caFiles
		out = append(out, spec)
	}
	return out, nil
}

// resolveConfigPath resolves a declared path against project.yml's directory and requires that it exists.
func resolveConfigPath(dir, where, field, path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	//nolint:gosec // G304: path is an operator-specified configuration file
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("%s: %s: %w", where, field, err)
	}
	return path, nil
}

// validateGit checks one project's git block.
func validateGit(label string, spec *ProjectSpec, dir string, warnings *[]string) error {
	git := &spec.Git
	if git.SyncInterval < 0 {
		return fmt.Errorf("%s: git: sync_interval must not be negative", label)
	}
	policy := git.HostKeyPolicy
	if policy == "" {
		policy = PolicyAPI
	}
	if !policy.Valid() {
		return fmt.Errorf("%s: git: unknown host_key_policy %q", label, git.HostKeyPolicy)
	}
	switch policy {
	case PolicyKnownHosts:
		if git.KnownHostsFile == "" {
			return fmt.Errorf("%s: git: host_key_policy known_hosts requires known_hosts_file", label)
		}
	case PolicyCA:
		if len(git.CAFiles) == 0 {
			return fmt.Errorf("%s: git: host_key_policy ca requires at least one ca_files entry", label)
		}
	}
	if git.KnownHostsFile != "" && !filepath.IsAbs(git.KnownHostsFile) {
		git.KnownHostsFile = filepath.Join(dir, git.KnownHostsFile)
	}
	for i := range git.CAFiles {
		if !filepath.IsAbs(git.CAFiles[i]) {
			git.CAFiles[i] = filepath.Join(dir, git.CAFiles[i])
		}
	}
	if git.SSHKey != "" {
		found := false
		for _, key := range spec.SSH.StaticKeys {
			if key.Name == git.SSHKey {
				found = true
				break
			}
		}
		if !found {
			// The key may exist only in the database; syncs resolve keys by name from the DB, so this is a
			// warning rather than a fatal error.
			*warnings = append(*warnings, fmt.Sprintf("%s: git: ssh_key %q is not one of the project's ssh.static_keys; it may still resolve from the database", label, git.SSHKey))
		}
	}
	seen := map[string]struct{}{}
	for i, key := range git.HostKeys {
		where := fmt.Sprintf("%s: git.host_keys[%d]", label, i)
		if key.Host == "" {
			return errors.New(where + " needs a host")
		}
		if _, dup := seen[key.Host]; dup {
			return fmt.Errorf("%s: duplicate git host key %q", where, key.Host)
		}
		seen[key.Host] = struct{}{}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey)); err != nil {
			return fmt.Errorf("%s: parse public key: %w", where, err)
		}
	}
	return nil
}

// Load reads the server.yml and project.yml files, resolves each project's .strangsible.yml.
func Load(serverPath, projectPath string) (Config, error) {
	cfg := Config{}
	var err error
	if cfg.Server, err = readServer(serverPath); err != nil {
		return Config{}, err
	}
	project, err := readProject(projectPath)
	if err != nil {
		return Config{}, err
	}
	if err := normalizeProjectSpecs(&project); err != nil {
		return Config{}, err
	}

	projectDir := filepath.Dir(projectPath)
	sharedStaticKeys, err := resolveStaticKeys(project.SSH.StaticKeys, projectDir, "project: ssh")
	if err != nil {
		return Config{}, err
	}
	sharedUserCAs, err := resolveUserCAs(project.SSH.UserCAs, projectDir, "project: ssh", "user_cas")
	if err != nil {
		return Config{}, err
	}
	sharedHostCAs, err := resolveHostCAsField(project.SSH.HostCAs, projectDir, "project: ssh", "host_cas")
	if err != nil {
		return Config{}, err
	}
	sharedKnownHosts := project.SSH.KnownHostKeys
	cfg.Projects = make([]ProjectConfig, 0, len(project.Projects))
	var warnings []string
	for i := range project.Projects {
		spec := &project.Projects[i]
		label := fmt.Sprintf("project: project %q", spec.Name)
		if spec.Path == "" {
			return Config{}, fmt.Errorf("%s needs a path", label)
		}
		if err := validateRetention(label, &spec.Retention); err != nil {
			return Config{}, err
		}
		if err := validateHostCleanup(label, &spec.HostCleanup); err != nil {
			return Config{}, err
		}
		p := spec.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(projectDir, p)
		}
		path, err := filepath.Abs(p)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", label, err)
		}
		spec.Path = path
		staticKeys, err := resolveStaticKeys(spec.SSH.StaticKeys, projectDir, label)
		if err != nil {
			return Config{}, err
		}
		staticKeys, err = mergeUnique(staticKeys, sharedStaticKeys, spec.SSH.Modes.StaticKeys, "static_keys", func(k SSHKeySpec) string { return k.Name })
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", label, err)
		}
		userCAs, err := resolveUserCAs(spec.SSH.UserCAs, projectDir, label, "user_cas")
		if err != nil {
			return Config{}, err
		}
		userCAs, err = mergeUnique(userCAs, sharedUserCAs, spec.SSH.Modes.UserCAs, "user_cas", func(c SSHCertificateSpec) string { return c.Name })
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", label, err)
		}
		hostCAs, err := resolveHostCAsField(spec.SSH.HostCAs, projectDir, label, "host_cas")
		if err != nil {
			return Config{}, err
		}
		hostCAs, err = mergeUnique(hostCAs, sharedHostCAs, spec.SSH.Modes.HostCAs, "host_cas", func(k SSHHostKeySpec) string { return k.Name })
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", label, err)
		}
		knownHostKeys, err := mergeUnique(spec.SSH.KnownHostKeys, sharedKnownHosts,
			spec.SSH.Modes.KnownHostKeys, "known_host_keys", gitHostKeyID)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", label, err)
		}
		spec.SSH.StaticKeys = staticKeys
		spec.SSH.UserCAs = userCAs
		spec.SSH.HostCAs = hostCAs
		spec.SSH.KnownHostKeys = knownHostKeys

		if spec.Git.IsSet() {
			spec.Git.HostKeys, _ = mergeUnique(spec.Git.HostKeys, knownHostKeys,
				MergeModeMerge, "known_host_keys", gitHostKeyID)
			if err := validateGit(label, spec, projectDir, &warnings); err != nil {
				return Config{}, err
			}
			cfg.Projects = append(cfg.Projects, ProjectConfig{
				Name:        spec.Name,
				Path:        path,
				Git:         spec.Git,
				Retention:   spec.Retention,
				HostCleanup: spec.HostCleanup,
				WorkingDir:  path,
				Vars:        spec.Vars,
				SSHKeys:     staticKeys,
				UserCAs:     userCAs,
				HostCAs:     hostCAs,
				Roles:       spec.Roles,
			})
			continue
		}
		t, err := LoadProject(*spec, path, nil, nil)
		if err != nil {
			return Config{}, err
		}
		cfg.Projects = append(cfg.Projects, t)
	}

	if err := cfg.Server.validate(); err != nil {
		return Config{}, err
	}
	cfg.Warnings = warnings
	return cfg, nil
}
