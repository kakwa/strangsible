package cfg

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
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
	// Warnings holds non-fatal configuration problems found while loading.
	// They do not stop startup; the callers log them so operators can fix
	// the configuration.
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

// ProjectSSHConfig holds project.yml root-level SSH settings shared by every
// project in the inventory, so they are declared once instead of repeated in
// every project's git block.
type ProjectSSHConfig struct {
	// WellknownHostKeys are host keys of well-known git servers (GitHub,
	// GitLab, ...) trusted up front. They are merged into every project's
	// git.host_keys at load time, so projects do not repeat the same block.
	WellknownHostKeys []GitHostKeySpec `yaml:"wellknown_host_keys,omitempty"`
	// Certificates are short-lived certificate authorities shared by every
	// project in the inventory. They are merged into every project's
	// ssh_certificates at load time, so projects sharing one CA do not
	// repeat the same block; a project declaring the same name keeps its
	// own entry.
	Certificates []SSHCertificateSpec `yaml:"certificates,omitempty"`
}

// UnmarshalYAML accepts the current `projects:` list plus the legacy
// `collections:` and older `targets:` lists used by older project.yml files.
// At most one list may be given; specifying more than one is a configuration
// error.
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
	// Retention overrides the server's default run-history policy for this
	// project. Only MaxAge and MaxCount are used here; the maintenance
	// interval is process-wide.
	Retention RetentionConfig `yaml:"retention,omitempty"`
	// HostCleanup overrides the server's host-cleanup delay for this
	// project. Only Delay is used here.
	HostCleanup HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	// Vars are template variables available in the project's .strangsible.yml
	// (working_dir, playbook, inventory and schedule) in addition to the
	// built-in Name and Branch variables.
	Vars map[string]string `yaml:"vars,omitempty"`
	// SSHKeys are private keys loaded into the database at startup and
	// offered to workers dialing hosts of this project.
	SSHKeys []SSHKeySpec `yaml:"ssh_keys,omitempty"`
	// SSHCertificates are the short-lived certificate authorities the
	// project's .strangsible.yml may reference by name through
	// `ssh.certificate`. The signing material paths resolve against
	// project.yml, like ssh_keys.
	SSHCertificates []SSHCertificateSpec `yaml:"ssh_certificates,omitempty"`
	// SSHHostKeys are the host-key verification sources the project's
	// .strangsible.yml may reference by name through `ssh.host_key`. The
	// paths resolve against project.yml.
	SSHHostKeys []SSHHostKeySpec `yaml:"ssh_host_keys,omitempty"`
	// Roles maps directory (LDAP/OAuth2) group names to the role they grant
	// in this project, on top of server.yml's auth.roles mapping. Project
	// mappings only raise the role for this project; they never lower it.
	Roles map[string]string `yaml:"roles,omitempty"`
}

// SSHKeySpec is one private key declared in project.yml. PrivateKey may
// hold the PEM material inline, or PrivateKeyFile may point at a file (paths
// resolve against project.yml). Managers load the resolved key into the
// database at startup, so the YAML stays the source of truth for these keys;
// the resolved absolute path stays in PrivateKeyFile so a playbook can
// reference the key by name and still read it when it dials.
type SSHKeySpec struct {
	Name           string `yaml:"name"`
	PrivateKey     string `yaml:"private_key,omitempty"`
	PrivateKeyFile string `yaml:"private_key_file,omitempty"`
	Passphrase     string `yaml:"passphrase,omitempty"`
}

// SSHCertificateSpec is one short-lived certificate authority declared in
// project.yml. The project's .strangsible.yml references it by name through
// `ssh.certificate`; the repository itself never names signing material.
// File paths resolve against project.yml's directory at load time.
type SSHCertificateSpec struct {
	// Name identifies the certificate authority in the project; it is
	// referenced by `ssh.certificate` in .strangsible.yml.
	Name string `yaml:"name"`
	// Backend selects how certificates are signed: internal (a local CA
	// private key) or vault (Vault's SSH secrets engine).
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
	// Vault configures the vault backend.
	Vault *SSHCertVaultSpec `yaml:"vault,omitempty"`
}

// SSHCertInternalSpec configures signing with a local CA private key.
type SSHCertInternalSpec struct {
	// CAKeyFile is the CA private key in PEM form.
	CAKeyFile string `yaml:"ca_key_file"`
}

// SSHCertVaultSpec configures Vault's SSH secrets engine. Credentials can
// come from YAML or, preferably, from files (e.g. mounted AppRole secrets).
// File paths resolve against project.yml's directory at load time.
type SSHCertVaultSpec struct {
	Addr         string `yaml:"addr"`
	Namespace    string `yaml:"namespace,omitempty"`
	Mount        string `yaml:"mount,omitempty"`
	Role         string `yaml:"role"`
	AuthMount    string `yaml:"auth_mount,omitempty"`
	RoleID       string `yaml:"role_id,omitempty"`
	RoleIDFile   string `yaml:"role_id_file,omitempty"`
	SecretID     string `yaml:"secret_id,omitempty"`
	SecretIDFile string `yaml:"secret_id_file,omitempty"`
	CACertFile   string `yaml:"ca_cert_file,omitempty"`
}

// SSHHostKeySpec is one host-key verification source declared in
// project.yml. The project's .strangsible.yml references it by name through
// `ssh.host_key`;
// which half the policy uses depends on the playbook's host_key_policy. File
// paths resolve against project.yml's directory at load time.
type SSHHostKeySpec struct {
	// Name identifies the host-key source in the project; it is referenced
	// by `ssh.host_keys` in .strangsible.yml.
	Name string `yaml:"name"`
	// KnownHostsFile is the known_hosts file of the known_hosts policy.
	KnownHostsFile string `yaml:"known_hosts_file,omitempty"`
	// CAFiles are the host-certificate CA files of the ca policy.
	CAFiles []string `yaml:"ca_files,omitempty"`
}

// GitConfig describes the upstream git repository of a project. When set,
// strangsible clones the repository into the project's path and keeps it pinned
// to the tracked ref on every sync.
type GitConfig struct {
	// URL is the repository URL.
	URL string `yaml:"url,omitempty"`
	// Ref is a branch, tag or commit to track.
	Ref string `yaml:"ref,omitempty"`
	// Branch is the tracked branch; shorthand for Ref when Ref is empty.
	Branch string `yaml:"branch,omitempty"`
	// Token is an optional credential embedded in https clone/fetch URLs.
	Token string `yaml:"token,omitempty"`
	// SSHKey names a key of the project's ssh_keys pool that authenticates
	// SSH clone/fetch. The key material is read from the database on every
	// sync, so keys added or rotated through the API take effect without a
	// restart, and nothing is written to disk.
	SSHKey string `yaml:"ssh_key,omitempty"`
	// HostKeyPolicy is how the git server's host key is verified: the same
	// policies as for hosts (see the server's ssh.host_key_policy). It
	// defaults to api, so an unknown git server key waits for approval over
	// the project's host-keys API.
	HostKeyPolicy HostKeyPolicy `yaml:"host_key_policy,omitempty"`
	// KnownHostsFile is the known_hosts file of the known_hosts policy.
	// Relative paths resolve against project.yml.
	KnownHostsFile string `yaml:"known_hosts_file,omitempty"`
	// CAFiles are the host-certificate CA files of the ca policy. Relative
	// paths resolve against project.yml.
	CAFiles []string `yaml:"ca_files,omitempty"`
	// HostKeys are host keys of the git server trusted up front: they are
	// stored as approved records at startup, like ssh_keys. Well-known keys
	// for GitHub, GitLab and Codeberg are listed in the docs.
	HostKeys []GitHostKeySpec `yaml:"host_keys,omitempty"`
	// SyncInterval is how often the server pulls the repository in the
	// background: with a positive value the checkout is re-synced to the
	// tracked ref on that interval, in addition to the startup sync and the
	// hook endpoint. Unset or zero keeps git sync to startup and hooks only.
	SyncInterval time.Duration `yaml:"sync_interval,omitempty"`
	// SubmodulesSync enables git submodule synchronization: on every sync
	// the repository's submodules are initialized and updated to the
	// revisions recorded in the checkout, recursing into nested submodules,
	// over the superproject's transport (token or SSH key). Off by default.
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

// IsSSH reports whether the repository URL uses the SSH transport: an ssh://
// URL or the scp-like [user@]host:path form.
func (g GitConfig) IsSSH() bool {
	if strings.HasPrefix(g.URL, "ssh://") {
		return true
	}
	// The scp-like form has no scheme separator; every other scheme
	// (https, http, file, ...) carries "://" somewhere in the URL.
	return !strings.Contains(g.URL, "://") && strings.Contains(g.URL, ":")
}

// EffectiveRef returns the ref the checkout is pinned to: Ref when set,
// otherwise Branch.
func (g GitConfig) EffectiveRef() string {
	if g.Ref != "" {
		return g.Ref
	}
	return g.Branch
}

// validateWellknownHostKeys checks the inventory's well-known host keys:
// every entry needs a host and a public key parseable in authorized_keys
// form. They are merged into the projects' git host keys later, so structural
// mistakes fail before any project is resolved.
func validateWellknownHostKeys(sshConfig *ProjectSSHConfig) error {
	for i, key := range sshConfig.WellknownHostKeys {
		where := fmt.Sprintf("project: ssh.wellknown_host_keys[%d]", i)
		if key.Host == "" {
			return errors.New(where + " needs a host")
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.PublicKey)); err != nil {
			return fmt.Errorf("%s: parse public key: %w", where, err)
		}
	}
	return nil
}

// mergeWellknownHostKeys appends the inventory's well-known host keys to a
// project's git host keys, skipping entries already present (same host and
// key). A project declaring the same host with a different key keeps both
// entries, so validateGit reports the conflicting duplicate host.
func mergeWellknownHostKeys(keys, wellknown []GitHostKeySpec) []GitHostKeySpec {
	if len(wellknown) == 0 {
		return keys
	}
	out := make([]GitHostKeySpec, len(keys), len(keys)+len(wellknown))
	copy(out, keys)
	seen := make(map[string]struct{}, len(out))
	for _, key := range out {
		seen[key.Host+"\x00"+key.PublicKey] = struct{}{}
	}
	for _, key := range wellknown {
		id := key.Host + "\x00" + key.PublicKey
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, key)
	}
	return out
}

// mergeSSHCertificates appends the inventory's shared certificate
// authorities to a project's ssh_certificates list, skipping entries whose
// name the project already declares: a project-specific entry wins over the
// shared one with the same name.
func mergeSSHCertificates(certs, shared []SSHCertificateSpec) []SSHCertificateSpec {
	if len(shared) == 0 {
		return certs
	}
	out := make([]SSHCertificateSpec, len(certs), len(certs)+len(shared))
	copy(out, certs)
	seen := make(map[string]struct{}, len(out))
	for _, cert := range out {
		seen[cert.Name] = struct{}{}
	}
	for _, cert := range shared {
		if _, dup := seen[cert.Name]; dup {
			continue
		}
		seen[cert.Name] = struct{}{}
		out = append(out, cert)
	}
	return out
}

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
	if err := validateWellknownHostKeys(&project.SSH); err != nil {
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

// validateProjectVars checks the vars of one project.yml entry. Keys are
// referenced as template variables ({{ .key }}) in the project's
// .strangsible.yml, so they must be referenceable identifiers and must not
// shadow the built-in Name and Branch variables.
func validateProjectVars(spec *ProjectSpec) error {
	for k := range spec.Vars {
		if k == "Name" || k == "Branch" {
			return fmt.Errorf("project: project %q: vars key %q is reserved (Name and Branch are built-in)", spec.Name, k)
		}
		if !validPlaybookName(k) {
			return fmt.Errorf("project: project %q: invalid vars key %q (use letters, digits, '.', '_' or '-')", spec.Name, k)
		}
	}
	return nil
}

// resolveSSHKeys reads the key material of one project's ssh_keys list
// and validates that every entry parses as an SSH private key. Relative
// private_key_file paths resolve against project.yml's directory, the same
// way project paths do; the resolved absolute path is kept so a playbook
// can reference the key by name and still read it at dial time.
func resolveSSHKeys(specs []SSHKeySpec, dir, label string) ([]SSHKeySpec, error) {
	out := make([]SSHKeySpec, 0, len(specs))
	seen := map[string]struct{}{}
	for i, spec := range specs {
		where := fmt.Sprintf("%s: ssh_keys[%d]", label, i)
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
		var err error
		if spec.Passphrase != "" {
			_, err = ssh.ParsePrivateKeyWithPassphrase([]byte(spec.PrivateKey), []byte(spec.Passphrase))
		} else {
			_, err = ssh.ParsePrivateKey([]byte(spec.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("%s: ssh_keys[%d] (%q): %w", label, i, spec.Name, err)
		}
	}
	return out, nil
}

// resolveSSHCertificates validates one ssh_certificates list (a project's or
// the inventory's shared ssh.certificates) and resolves its signing material
// paths against project.yml's directory. The project's .strangsible.yml
// references these entries by name only; everything a semi-trusted repository
// could point at arbitrary paths with lives here. field names the YAML list in
// error messages.
func resolveSSHCertificates(specs []SSHCertificateSpec, dir, label, field string) ([]SSHCertificateSpec, error) {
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
			return nil, fmt.Errorf("%s: backend must be %q or %q (got %q)",
				where, CertificateInternal, CertificateVault, spec.Backend)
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

		switch spec.Backend {
		case CertificateInternal:
			if spec.Internal == nil || spec.Internal.CAKeyFile == "" {
				return nil, errors.New(where + ": internal requires internal.ca_key_file")
			}
			if spec.Vault != nil {
				return nil, errors.New(where + ": the internal backend does not take a vault block")
			}
			internal := *spec.Internal
			caKeyFile, err := resolveConfigPath(dir, where, "ca_key_file", internal.CAKeyFile)
			if err != nil {
				return nil, err
			}
			internal.CAKeyFile = caKeyFile
			spec.Internal = &internal
		case CertificateVault:
			if spec.Vault == nil {
				return nil, errors.New(where + ": vault requires a vault block")
			}
			if spec.Internal != nil {
				return nil, errors.New(where + ": the vault backend does not take an internal block")
			}
			v := spec.Vault
			u, err := url.Parse(v.Addr)
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return nil, fmt.Errorf("%s: vault.addr %q must be an http(s) URL", where, v.Addr)
			}
			if v.Role == "" {
				return nil, errors.New(where + ": vault.role is required")
			}
			if (v.RoleID == "" && v.RoleIDFile == "") || (v.SecretID == "" && v.SecretIDFile == "") {
				return nil, errors.New(where + ": vault requires role_id/secret_id or role_id_file/secret_id_file")
			}
			if v.Mount == "" {
				v.Mount = "ssh"
			}
			if v.AuthMount == "" {
				v.AuthMount = "approle"
			}
			v.RoleIDFile, err = resolveConfigPath(dir, where, "role_id_file", v.RoleIDFile)
			if err != nil {
				return nil, err
			}
			v.SecretIDFile, err = resolveConfigPath(dir, where, "secret_id_file", v.SecretIDFile)
			if err != nil {
				return nil, err
			}
			v.CACertFile, err = resolveConfigPath(dir, where, "ca_cert_file", v.CACertFile)
			if err != nil {
				return nil, err
			}
			spec.Vault = v
		}
		out = append(out, spec)
	}
	return out, nil
}

// resolveSSHHostKeys validates one project's ssh_host_keys list and resolves
// its verification file paths against project.yml's directory.
func resolveSSHHostKeys(specs []SSHHostKeySpec, dir, label string) ([]SSHHostKeySpec, error) {
	out := make([]SSHHostKeySpec, 0, len(specs))
	seen := map[string]struct{}{}
	for i, spec := range specs {
		where := fmt.Sprintf("%s: ssh_host_keys[%d]", label, i)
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

// resolveConfigPath resolves one declared file path against the directory of
// project.yml and requires that it exists, so a typo fails at load instead of
// at the first dial. Empty paths pass through untouched.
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

// validateGit checks one project's git block and resolves its file paths
// against the project file's directory. It is only called for projects with
// an upstream repository configured. Non-fatal problems are appended to
// warnings.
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
		for _, key := range spec.SSHKeys {
			if key.Name == git.SSHKey {
				found = true
				break
			}
		}
		if !found {
			// The key may exist only in the database (added via the API or
			// imported); syncs resolve the key by name from the DB, so this
			// is a warning rather than a fatal error.
			*warnings = append(*warnings, fmt.Sprintf("%s: git: ssh_key %q is not one of the project's ssh_keys; it may still resolve from the database", label, git.SSHKey))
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

	// Relative project paths resolve against the project file's directory
	// (not the working directory), so a project.yml can be placed next to
	// the projects it lists.
	projectDir := filepath.Dir(projectPath)
	// The inventory's shared certificate authorities apply to every project,
	// so projects sharing one CA do not repeat the same block. Their signing
	// material paths resolve against project.yml, like every other
	// certificate path.
	sharedCerts, err := resolveSSHCertificates(project.SSH.Certificates, projectDir, "project: ssh", "certificates")
	if err != nil {
		return Config{}, err
	}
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
		keys, err := resolveSSHKeys(spec.SSHKeys, projectDir, label)
		if err != nil {
			return Config{}, err
		}
		spec.SSHKeys = keys
		certs, err := resolveSSHCertificates(spec.SSHCertificates, projectDir, label, "ssh_certificates")
		if err != nil {
			return Config{}, err
		}
		certs = mergeSSHCertificates(certs, sharedCerts)
		spec.SSHCertificates = certs
		hostKeys, err := resolveSSHHostKeys(spec.SSHHostKeys, projectDir, label)
		if err != nil {
			return Config{}, err
		}
		spec.SSHHostKeys = hostKeys
		if spec.Git.IsSet() {
			// The inventory's well-known host keys apply to every git-backed
			// project, so projects do not repeat the same host_keys block.
			spec.Git.HostKeys = mergeWellknownHostKeys(spec.Git.HostKeys, project.SSH.WellknownHostKeys)
			if err := validateGit(label, spec, projectDir, &warnings); err != nil {
				return Config{}, err
			}
		}
		if spec.Git.IsSet() {
			// A git-backed project's .strangsible.yml lives inside the repository
			// and may not exist before the first clone; the project
			// manager loads it once the checkout is in place.
			cfg.Projects = append(cfg.Projects, ProjectConfig{
				Name:            spec.Name,
				Path:            path,
				Git:             spec.Git,
				Retention:       spec.Retention,
				HostCleanup:     spec.HostCleanup,
				WorkingDir:      path,
				Vars:            spec.Vars,
				SSHKeys:         keys,
				SSHCertificates: certs,
				SSHHostKeys:     hostKeys,
				Roles:           spec.Roles,
			})
			continue
		}
		t, err := LoadProject(*spec, path, nil)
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
