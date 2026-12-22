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
	// Server holds process-level settings (server.yml).
	Server ServerConfig
	// Projects are the Ansible projects to apply, each resolved from a
	// project.yml entry and its directory's .strangsible.yml.
	Projects []ProjectConfig
	// Warnings holds non-fatal problems found while loading; they do not stop startup and the callers log them so
	// operators can fix the configuration.
	Warnings []string
}

// Project returns the project with the given name.
func (c Config) Project(name string) (ProjectConfig, bool) {
	for _, t := range c.Projects {
		if t.Name == name {
			return t, true
		}
	}
	return ProjectConfig{}, false
}

// ProjectInventory is the content of project.yml: the inventory of
// Ansible projects (projects) that strangsible applies.
type ProjectInventory struct {
	// Projects is the ordered list of projects to apply.
	Projects []ProjectSpec `yaml:"projects"`
	// SSH holds settings shared by every project in the inventory.
	SSH ProjectSSHConfig `yaml:"ssh,omitempty"`
}

// MergeMode controls how a project's list combines with the shared list: "merge" (default) adds shared entries the project
// does not name; "override" uses only the project's own entries.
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

// SSHModes controls how each per-project SSH list combines with the root
// (shared) ssh list. Missing/empty means merge.
type SSHModes struct {
	KnownHostKeys MergeMode `yaml:"known_host_keys,omitempty"`
	StaticKeys    MergeMode `yaml:"static_keys,omitempty"`
	UserCAs       MergeMode `yaml:"user_cas,omitempty"`
	HostCAs       MergeMode `yaml:"host_cas,omitempty"`
}

// ProjectSSHConfig holds SSH material: at root level it defines shared entries merged into projects by default, inside a
// project it defines project entries and per-list combination modes.
type ProjectSSHConfig struct {
	// Modes controls per-list combination with the root shared ssh block.
	// Only meaningful inside a project; ignored at root.
	Modes SSHModes `yaml:"modes,omitempty"`
	// KnownHostKeys are git server host keys trusted up front. At root they
	// are merged into every git-backed project's git.host_keys.
	KnownHostKeys []GitHostKeySpec `yaml:"known_host_keys,omitempty"`
	// StaticKeys are private keys loaded into the database at startup and
	// offered to workers dialing this project's hosts.
	StaticKeys []SSHKeySpec `yaml:"static_keys,omitempty"`
	// UserCAs are short-lived user certificate signing mechanisms, referenced
	// by name from .strangsible.yml (`ssh.certificate`).
	UserCAs []SSHCertificateSpec `yaml:"user_cas,omitempty"`
	// HostCAs are host-key verification sources (host CAs / known_hosts
	// files), referenced by name from .strangsible.yml (`ssh.host_key`).
	HostCAs []SSHHostKeySpec `yaml:"host_cas,omitempty"`
}

// UnmarshalYAML accepts the current `projects:` list plus the legacy `collections:` and older `targets:` lists used by older
// project.yml files; at most one list may be given, and specifying more than one is a configuration error.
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
	// Name is the project's identifier. It is globally unique and exposed as
	// the project name in the versioned API.
	Name string `yaml:"name"`
	// Path is the directory of the Ansible project (the directory that
	// contains .strangsible.yml).
	Path string `yaml:"path"`
	// Git describes the upstream repository of the project. When set,
	// strangsible clones the repository into Path and keeps it in sync.
	Git GitConfig `yaml:"git,omitempty"`
	// Retention overrides the server's default run-history policy; only MaxAge and MaxCount are used here, the
	// maintenance interval is process-wide.
	Retention RetentionConfig `yaml:"retention,omitempty"`
	// HostCleanup overrides the server's host-cleanup delay for this
	// project. Only Delay is used here.
	HostCleanup HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	// Vars are template variables (working_dir, playbook, inventory, schedule) available in the project's
	// .strangsible.yml in addition to the built-in Name and Branch variables.
	Vars map[string]string `yaml:"vars,omitempty"`
	// SSH holds this project's SSH keys/CAs and per-list merge modes.
	SSH ProjectSSHConfig `yaml:"ssh,omitempty"`
	// Roles maps directory (LDAP/OAuth2) group names to the role they grant in this project, on top of server.yml's
	// auth.roles mapping; project mappings only raise the role, they never lower it.
	Roles map[string]string `yaml:"roles,omitempty"`
}

// SSHKeySpec is one private key in project.yml: PEM inline (PrivateKey) or a file (PrivateKeyFile, paths resolve against
// project.yml); the resolved path stays in PrivateKeyFile so a playbook can read the key by name when it dials.
type SSHKeySpec struct {
	Name           string `yaml:"name"`
	PrivateKey     string `yaml:"private_key,omitempty"`
	PrivateKeyFile string `yaml:"private_key_file,omitempty"`
	Passphrase     string `yaml:"passphrase,omitempty"`
}

// SSHCertificateSpec is one short-lived certificate authority in project.yml, referenced by name through `ssh.certificate`;
// the repository never names signing material. Paths resolve against project.yml's directory at load time.
type SSHCertificateSpec struct {
	// Name identifies the certificate authority in the project; it is
	// referenced by `ssh.certificate` in .strangsible.yml.
	Name string `yaml:"name"`
	// Backend selects how certificates are signed: internal (a local CA
	// private key).
	Backend CertificateBackend `yaml:"backend"`
	// TTL is the requested certificate validity, between 1m and 24h. It
	// defaults to 10m.
	TTL string `yaml:"ttl,omitempty"`
	// Principals are the additional identity principals requested for the
	// certificate; the connecting user is always added.
	Principals []string `yaml:"principals,omitempty"`
	// KeyIDPrefix prefixes the certificate key IDs; it defaults to
	// strangsible.
	KeyIDPrefix string `yaml:"key_id_prefix,omitempty"`
	// Internal configures the internal backend.
	Internal *SSHCertInternalSpec `yaml:"internal,omitempty"`
}

// SSHCertInternalSpec configures signing with a local CA private key.
type SSHCertInternalSpec struct {
	// CAKeyFile is the CA private key in PEM form.
	CAKeyFile string `yaml:"ca_key_file"`
}

// SSHHostKeySpec is one host-key verification source in project.yml, referenced by name through `ssh.host_key`; which half
// of the policy it serves depends on the playbook's host_key_policy. Paths resolve against project.yml's directory.
type SSHHostKeySpec struct {
	// Name identifies the host-key source in the project; it is referenced
	// by `ssh.host_key` in .strangsible.yml.
	Name string `yaml:"name"`
	// KnownHostsFile is the known_hosts file of the known_hosts policy.
	KnownHostsFile string `yaml:"known_hosts_file,omitempty"`
	// CAFiles are the host-certificate CA files of the ca policy.
	CAFiles []string `yaml:"ca_files,omitempty"`
}

// GitConfig describes a project's upstream git repository: when set, strangsible clones it into the project's path and
// keeps the checkout pinned to the tracked ref on every sync.
type GitConfig struct {
	// URL is the repository URL.
	URL string `yaml:"url,omitempty"`
	// Ref is a branch, tag or commit to track.
	Ref string `yaml:"ref,omitempty"`
	// Branch is the tracked branch; shorthand for Ref when Ref is empty.
	Branch string `yaml:"branch,omitempty"`
	// Token is an optional credential embedded in https clone/fetch URLs.
	Token string `yaml:"token,omitempty"`
	// SSHKey names a project static ssh key that authenticates clone/fetch. Material is read from the database on every
	// sync, so keys added or rotated via the API take effect without a restart, and nothing is written to disk.
	SSHKey string `yaml:"ssh_key,omitempty"`
	// HostKeyPolicy verifies the git server's host key with the same policies as hosts (server's ssh.host_key_policy);
	// it defaults to api, so an unknown key waits for approval over the project's host-keys API.
	HostKeyPolicy HostKeyPolicy `yaml:"host_key_policy,omitempty"`
	// KnownHostsFile is the known_hosts file of the known_hosts policy.
	// Relative paths resolve against project.yml.
	KnownHostsFile string `yaml:"known_hosts_file,omitempty"`
	// CAFiles are the host-certificate CA files of the ca policy. Relative
	// paths resolve against project.yml.
	CAFiles []string `yaml:"ca_files,omitempty"`
	// HostKeys are git server host keys trusted up front, stored as approved records at startup like static keys;
	// well-known keys for GitHub, GitLab and Codeberg are documented.
	HostKeys []GitHostKeySpec `yaml:"host_keys,omitempty"`
	// SyncInterval is how often the server pulls the repository in the background: a positive value re-syncs the checkout
	// to the tracked ref on that interval, besides the startup sync and hook endpoint; unset or zero means startup+hooks.
	SyncInterval time.Duration `yaml:"sync_interval,omitempty"`
	// SubmodulesSync initializes and updates submodules to the revisions recorded in the checkout on every sync, recursing
	// into nested submodules over the superproject's transport (token or SSH key); off by default.
	SubmodulesSync bool `yaml:"submodules_sync,omitempty"`
}

// GitHostKeySpec is one host key of a project's git server, declared trusted
// in project.yml.
type GitHostKeySpec struct {
	// Host is the git server's hostname, without port.
	Host string `yaml:"host"`
	// PublicKey is the server's public host key, in authorized_keys form.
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

// validateKnownHostKeys checks the inventory's git host keys: every entry needs a host and a public key parseable in
// authorized_keys form, so structural mistakes fail before any project is resolved.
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

// mergeUnique appends shared entries whose dedup key the project does not declare (a project entry wins); override mode
// keeps the project's own entries. field names the ssh.modes.* key used in error messages.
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

// gitHostKeyID is the dedup key of a git host key entry: host and public key.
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

// normalizeProjectSpecs checks the fields every loader needs. Path and policy
// validation are done only by Load.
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

// validateProjectRoles checks the roles map of one project.yml entry: every
// value must be a known role name.
func validateProjectRoles(spec *ProjectSpec) error {
	for group, raw := range spec.Roles {
		if _, err := auth.ParseRole(raw); err != nil {
			return fmt.Errorf("project: project %q: roles group %q: %w", spec.Name, group, err)
		}
	}
	return nil
}

// validateProjectVars checks one project.yml entry's vars: keys are referenced as {{ .key }} template variables, so they
// must be referenceable identifiers and must not shadow the built-in Name and Branch variables.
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

// resolveStaticKeys reads and validates a project's ssh.static_keys material; relative private_key_file paths resolve
// against project.yml's directory, and the resolved absolute path is kept so a playbook can read the key at dial time.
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

// resolveUserCAs validates one ssh.user_cas list and resolves its signing material paths against project.yml's directory;
// .strangsible.yml references entries by name only, confining what a semi-trusted repo can point at. field: YAML list.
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

// resolveConfigPath resolves a declared path against project.yml's directory and requires that it exists, so a typo fails
// at load instead of the first dial; empty paths pass through untouched.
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

// validateGit checks one project's git block, resolving paths against the project file's directory; it is only called
// for projects with an upstream, and non-fatal problems are appended to warnings.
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

// Load reads the server.yml and project.yml files and resolves each
// project's .strangsible.yml, applying defaults.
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

	// Relative project paths resolve against the project file's (not the working) directory, so a project.yml can sit
	// next to the projects it lists.
	projectDir := filepath.Dir(projectPath)
	// Shared root ssh material (resolved against project.yml). Per project the
	// lists are merged by default; ssh.modes.<list>: override opts out.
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
			// A git-backed project's .strangsib…ml lives inside the repository and may not exist before the
			// first clone; the project manager loads it once the checkout is in place.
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
		// Non-git projects render here with no secret store: any {{ .Secrets.* }} reference is a load error.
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
