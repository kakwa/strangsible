package cfg

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// ProjectConfig is one Ansible project: the project.yml entry merged with
// the named playbooks of its directory's .strangsible.yml.
type ProjectConfig struct {
	// Name is the project's identifier from the project. It is globally
	// unique and exposed as the project name in the versioned API.
	Name string
	// Path is the resolved directory of the Ansible project.
	Path string
	// Git is the upstream repository placeholder from the project.
	Git GitConfig
	// Retention is this project's run-history policy, overriding the
	// server default when it enables either rule.
	Retention RetentionConfig
	// HostCleanup overrides the server's host-cleanup delay when enabled.
	HostCleanup HostCleanupConfig

	// WorkingDir is the directory the playbooks run from. Ansible resolves
	// ansible.cfg, relative paths and roles relative to it. Defaults to
	// Path.
	WorkingDir string

	// Schedule is the project-level default for jobs that do not set their
	// own. Empty means jobs inherit server.yml's schedule. ScheduleJitter
	// is the project-level window inherited by jobs that do not set their
	// own; nil means they inherit the server's schedule_jitter.
	Schedule       string
	ScheduleJitter *time.Duration
	// Playbooks are the resolved, ordered jobs of this project.
	Playbooks []PlaybookConfig
	// Vars are the template variables declared for the project in
	// project.yml, available in its .strangsible.yml templates.
	Vars map[string]string
	// SSHKeys are the resolved static keys to load into the database at
	// startup. PrivateKeyFile holds the resolved absolute path when the
	// key was declared with a file.
	SSHKeys []SSHKeySpec
	// UserCAs are the resolved user certificate authorities the project's
	// .strangsible.yml references by name through ssh.certificate.
	UserCAs []SSHCertificateSpec
	// HostCAs are the resolved host-key verification sources the project's
	// .strangsible.yml references by name through ssh.host_key.
	HostCAs []SSHHostKeySpec
	// Roles are the project-scoped group-to-role mappings from project.yml,
	// applied on top of the server's auth.roles settings when resolving a
	// user's role for this project.
	Roles map[string]string
}

// Playbook returns the named playbook of the project.
func (t ProjectConfig) Playbook(name string) (PlaybookConfig, bool) {
	for _, pb := range t.Playbooks {
		if pb.Name == name {
			return pb, true
		}
	}
	return PlaybookConfig{}, false
}

// projectFile is the on-disk shape of a .strangsible.yml. Strict decoding of this
// struct rejects the old flat format (a list of file names plus a project-wide
// inventory) as well as misspelled keys.
type projectFile struct {
	WorkingDir     string         `yaml:"working_dir,omitempty"`
	Options        OptionsSpec    `yaml:"options,omitempty"`
	Schedule       string         `yaml:"schedule,omitempty"`
	ScheduleJitter string         `yaml:"schedule_jitter,omitempty"`
	Playbooks      []PlaybookSpec `yaml:"playbooks"`
}

// PlaybookSpec is one entry of the `playbooks` list in .strangsible.yml.
type PlaybookSpec struct {
	// Name identifies the job in the API, web UI and run history.
	Name string `yaml:"name"`
	// Playbook is the playbook file to execute, relative to working_dir
	// (or absolute).
	Playbook string `yaml:"playbook"`
	// Inventory is the inventory file or directory, relative to working_dir
	// (or absolute).
	Inventory string `yaml:"inventory"`
	// Schedule is a robfig/cron v3 expression for this job. It overrides
	// the project-level schedule.
	Schedule string `yaml:"schedule,omitempty"`
	// ScheduleJitter is the window over which runs sharing this job's
	// schedule are spread. It overrides the project-level window; 0s
	// disables jittering for this job.
	ScheduleJitter string `yaml:"schedule_jitter,omitempty"`
	// Secrets lists the named secret documents this job needs. Each name
	// references a secret stored for the project (managed over the API/UI);
	// the value is injected into the run under the strangsible_secrets variable
	// at the key of the name.
	Secrets []string `yaml:"secrets,omitempty"`
	// ExternalFacts, when true, injects the facts of every host in the
	// project into the run under the external_fact variable, keyed by host
	// name. One playbook can then consume another host's facts (for example
	// a monitoring URL gathered on a different node).
	ExternalFacts bool `yaml:"external_facts,omitempty"`
	// Options override the project-level `options` defaults for this job.
	Options OptionsSpec `yaml:"options,omitempty"`
}

// OptionsSpec is the `options` block, both as project-level defaults and as a
// per-playbook override. Pointer scalars distinguish "unset" from false/0 so
// defaults can be overridden explicitly.
type OptionsSpec struct {
	User string `yaml:"user,omitempty"`
	// Connection is the Ansible connection plugin used for the run. It
	// defaults to strangsible_ssh, the bridge into the process's SSH
	// multiplexer; other values (e.g. local) are passed through as-is.
	Connection             string   `yaml:"connection,omitempty"`
	Become                 *bool    `yaml:"become,omitempty"`
	BecomeMethod           string   `yaml:"become_method,omitempty"`
	BecomeUser             string   `yaml:"become_user,omitempty"`
	BecomePasswordFile     string   `yaml:"become_password_file,omitempty"`
	ConnectionPasswordFile string   `yaml:"connection_password_file,omitempty"`
	VaultPasswordFile      string   `yaml:"vault_password_file,omitempty"`
	SSH                    *SSHSpec `yaml:"ssh,omitempty"`
}

// SSHSpec is the YAML shape of the SSH transport options. A semi-trusted
// repository names credentials and host-key sources only through labels
// declared in the project's project.yml ssh block (static_keys, user_cas
// and host_cas); it never names a file path. Unknown labels fail on load.
type SSHSpec struct {
	// Enabled is accepted for backward compatibility but has no effect:
	// every playbook runs through the strangsible_ssh connection.
	Enabled *bool  `yaml:"enabled,omitempty"`
	User    string `yaml:"user,omitempty"`
	Port    *int   `yaml:"port,omitempty"`
	// PrivateKey is the name of an ssh.static_keys entry in project.yml. It
	// selects the static signer (and certificate subject) for the run.
	PrivateKey string `yaml:"private_key,omitempty"`
	UseAgent   *bool  `yaml:"use_agent,omitempty"`
	Password   string `yaml:"password,omitempty"`
	// HostKeyPolicy controls how unknown host keys are treated. The
	// known_hosts and ca policies require ssh.host_key.
	HostKeyPolicy HostKeyPolicy `yaml:"host_key_policy,omitempty"`
	// HostKey is the name of an ssh.host_cas entry in project.yml; the
	// known_hosts and ca policies read their verification material from
	// it.
	HostKey string `yaml:"host_key,omitempty"`
	// Certificate is the name of an ssh.user_cas entry in project.yml,
	// enabling short-lived user certificates.
	Certificate string `yaml:"certificate,omitempty"`
}

// PlaybookOptions holds the resolved Ansible and SSH options of one playbook.
type PlaybookOptions struct {
	User string
	// Connection is the Ansible connection plugin for the run. Always set:
	// it defaults to the strangsible_ssh bridge into the process's SSH
	// multiplexer.
	Connection             string
	Become                 bool
	BecomeMethod           string
	BecomeUser             string
	BecomePasswordFile     string
	ConnectionPasswordFile string
	VaultPasswordFile      string
	SSH                    SSHConfig
}

// PlaybookConfig is a validated, resolved entry of a project's playbooks list.
type PlaybookConfig struct {
	// Name is the job identifier used by the API, UI and run history.
	Name string
	// ProjectName is the project project this job belongs to.
	ProjectName string
	// ProjectPath is the project's project directory, used for default SSH
	// host-key files.
	ProjectPath string
	// Playbook is the configured playbook path (relative to WorkingDir).
	Playbook string
	// Inventory is the configured inventory path (relative to WorkingDir).
	Inventory string
	// WorkingDir is the absolute directory the job runs from.
	WorkingDir string
	// Schedule is the resolved robfig/cron v3 expression for this job.
	// Empty means it inherits server.yml's schedule. ScheduleJitter is the
	// resolved window runs sharing this job's schedule are spread over.
	// Nil means it inherits the project's (and ultimately the server's)
	// window; 0s disables jittering.
	Schedule       string
	ScheduleJitter *time.Duration
	// Secrets are the named secret documents this job declares. The worker
	// resolves their values from the store at run time and injects them under
	// the strangsible_secrets variable.
	Secrets []string
	// ExternalFacts, when true, makes the worker inject the facts of every
	// project host into the run under the external_fact variable, keyed by
	// host name.
	ExternalFacts bool
	// Options are the merged project-level and per-playbook options.
	Options PlaybookOptions
}

// SSHKey identifies this playbook's SSH manager. Managers are scoped per job
// so that different playbooks can use different credentials and host-key
// policies; the same key is used by the host-key approval API.
func (p PlaybookConfig) SSHKey() string {
	return p.ProjectName + "/" + p.Name
}

// PlaybookPath resolves the playbook file against WorkingDir.
func (p PlaybookConfig) PlaybookPath() string {
	if filepath.IsAbs(p.Playbook) {
		return p.Playbook
	}
	return filepath.Join(p.WorkingDir, p.Playbook)
}

// InventoryPath resolves the inventory against WorkingDir.
func (p PlaybookConfig) InventoryPath() string {
	if filepath.IsAbs(p.Inventory) {
		return p.Inventory
	}
	return filepath.Join(p.WorkingDir, p.Inventory)
}

// Args builds the ansible-playbook argument list for this job. --diff is
// always included; the become flags are only passed when become is enabled.
// An optional first argument enables Ansible's check (dry-run) mode for one
// run without changing the project configuration.
func (p PlaybookConfig) Args(check ...bool) []string {
	enabled := len(check) > 0 && check[0]
	return p.ArgsWithLimit(enabled, "")
}

// ArgsWithLimit builds the argument list for one run, optionally restricting
// Ansible to a host pattern with --limit. The pattern is passed as a separate
// argv element, never through a shell.
func (p PlaybookConfig) ArgsWithLimit(check bool, limit string) []string {
	args := []string{"--diff", "-i", p.Inventory}
	if check {
		args = append(args, "--check")
	}
	if limit != "" {
		args = append(args, "--limit", limit)
	}
	if p.Options.Connection != "" {
		args = append(args, "--connection", p.Options.Connection)
	}

	if p.Options.User != "" {
		args = append(args, "-u", p.Options.User)
	}
	if p.Options.Become {
		args = append(args, "-b")
		if p.Options.BecomeMethod != "" {
			args = append(args, "--become-method", p.Options.BecomeMethod)
		}
		if p.Options.BecomeUser != "" {
			args = append(args, "--become-user", p.Options.BecomeUser)
		}
		if p.Options.BecomePasswordFile != "" {
			args = append(args, "--become-password-file", p.Options.BecomePasswordFile)
		}
	}
	if p.Options.ConnectionPasswordFile != "" {
		args = append(args, "--connection-password-file", p.Options.ConnectionPasswordFile)
	}
	if p.Options.VaultPasswordFile != "" {
		args = append(args, "--vault-password-file", p.Options.VaultPasswordFile)
	}

	return append(args, p.Playbook)
}

// HostKeyPolicy controls how unknown SSH host keys are handled.
type HostKeyPolicy string

const (
	// PolicyKnownHosts verifies against a classic known_hosts file.
	PolicyKnownHosts HostKeyPolicy = "known_hosts"
	// PolicyAPI denies unknown keys until they are approved over the API/UI.
	PolicyAPI HostKeyPolicy = "api"
	// PolicyCA trusts host certificates signed by a configured CA.
	PolicyCA HostKeyPolicy = "ca"
	// PolicyAuto trusts the first key seen for a host and rejects later changes.
	PolicyAuto HostKeyPolicy = "auto"
	// PolicyInsecure accepts any host key. For development only.
	PolicyInsecure HostKeyPolicy = "insecure"
)

// Valid reports whether p is a known host key policy.
func (p HostKeyPolicy) Valid() bool {
	switch p {
	case PolicyKnownHosts, PolicyAPI, PolicyCA, PolicyAuto, PolicyInsecure:
		return true
	}
	return false
}

// CertificateBackend selects how ephemeral SSH user certificates are signed.
type CertificateBackend string

const (
	// CertificateInternal signs certificates with a local CA private key.
	CertificateInternal CertificateBackend = "internal"
	// CertificateVault signs certificates through Vault's SSH secrets engine.
	CertificateVault CertificateBackend = "vault"
)

// Valid reports whether b is a supported certificate backend.
func (b CertificateBackend) Valid() bool {
	return b == CertificateInternal || b == CertificateVault
}

// CertificateConfig is the resolved certificate configuration of one playbook.
type CertificateConfig struct {
	Backend     CertificateBackend
	TTL         time.Duration
	Principals  []string
	KeyIDPrefix string
	Internal    InternalCAConfig
	Vault       VaultCertificateConfig
}

// InternalCAConfig is the resolved local-CA certificate configuration.
type InternalCAConfig struct {
	CAKeyFile string
}

// VaultCertificateConfig is the resolved Vault certificate configuration.
// RoleID and SecretID may have been read from files at config load time.
type VaultCertificateConfig struct {
	Addr         string
	Namespace    string
	Mount        string
	Role         string
	AuthMount    string
	RoleID       string
	RoleIDFile   string
	SecretID     string
	SecretIDFile string
	CACertFile   string
}

// SSHConfig configures the persistent SSH connections owned by the Go process
// for one playbook.
type SSHConfig struct {
	Enabled              bool               `yaml:"enabled,omitempty"`
	User                 string             `yaml:"user,omitempty"`
	Port                 int                `yaml:"port,omitempty"`
	PrivateKeyFile       string             `yaml:"private_key_file,omitempty"`
	PrivateKeyPassphrase string             `yaml:"private_key_passphrase,omitempty"`
	UseAgent             bool               `yaml:"use_agent,omitempty"`
	Password             string             `yaml:"password,omitempty"`
	HostKeyPolicy        HostKeyPolicy      `yaml:"host_key_policy,omitempty"`
	KnownHostsFile       string             `yaml:"known_hosts_file,omitempty"`
	CAFiles              []string           `yaml:"ca_files,omitempty"`
	Certificate          *CertificateConfig `yaml:"certificate,omitempty"`
}

// LoadProject reads and validates the .strangsible.yml in path and returns the
// resolved project. The working_dir, playbook, inventory, schedule and
// schedule_jitter fields are Go templates. The available variables are the project's vars from
// project.yml (spec.Vars), the built-in Name (the project name) and Branch
// (the tracked ref, passed in vars when the project is reloaded after a sync
// of its git checkout), e.g. `inventory: inventories/{{ .Branch }}.ini`.
func LoadProject(spec ProjectSpec, path string, vars map[string]string) (ProjectConfig, error) {
	cfgPath := filepath.Join(path, ".strangsible.yml")
	//nolint:gosec // G304: path is the configured project directory
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return ProjectConfig{}, fmt.Errorf("project %q: read %q: %w", spec.Name, cfgPath, err)
	}
	var file projectFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return ProjectConfig{}, fmt.Errorf("project %q: parse .strangsible.yml: %w", spec.Name, err)
	}
	if len(file.Playbooks) == 0 {
		return ProjectConfig{}, fmt.Errorf("project %q: playbooks is required (non-empty list of named jobs)", spec.Name)
	}

	td := newTemplateData(spec, vars)
	if wd, err := td.render(file.WorkingDir); err != nil {
		return ProjectConfig{}, fmt.Errorf("project %q: working_dir: %w", spec.Name, err)
	} else {
		file.WorkingDir = wd
	}

	targetSchedule, err := resolveSchedule(file.Schedule, td, fmt.Sprintf("project %q", spec.Name))
	if err != nil {
		return ProjectConfig{}, err
	}
	targetJitter, err := resolveJitter(file.ScheduleJitter, td, fmt.Sprintf("project %q", spec.Name))
	if err != nil {
		return ProjectConfig{}, err
	}
	t := ProjectConfig{
		Name:           spec.Name,
		Path:           path,
		Git:            spec.Git,
		Retention:      spec.Retention,
		HostCleanup:    spec.HostCleanup,
		Schedule:       targetSchedule,
		ScheduleJitter: targetJitter,
		Vars:           spec.Vars,
		SSHKeys:        spec.SSH.StaticKeys,
		UserCAs:        spec.SSH.UserCAs,
		HostCAs:        spec.SSH.HostCAs,
		Roles:          spec.Roles,
	}
	switch file.WorkingDir {
	case "":
		t.WorkingDir = path
	default:
		wd, err := CheckedProjectPath(path, path, file.WorkingDir,
			fmt.Sprintf("project %q: working_dir", spec.Name))
		if err != nil {
			return ProjectConfig{}, err
		}
		t.WorkingDir = wd
	}

	seen := map[string]struct{}{}
	for _, ps := range file.Playbooks {
		if ps.Name == "" {
			return ProjectConfig{}, fmt.Errorf("project %q: every playbook needs a name", spec.Name)
		}
		if !validPlaybookName(ps.Name) {
			return ProjectConfig{}, fmt.Errorf("project %q: invalid playbook name %q (use letters, digits, '.', '_' or '-')", spec.Name, ps.Name)
		}
		if _, dup := seen[ps.Name]; dup {
			return ProjectConfig{}, fmt.Errorf("project %q: duplicate playbook name %q", spec.Name, ps.Name)
		}
		seen[ps.Name] = struct{}{}
		for _, secret := range ps.Secrets {
			if !ValidSecretName(secret) {
				return ProjectConfig{}, fmt.Errorf("project %q: playbook %q: invalid secret name %q (use letters, digits, '.', '_' or '-')", spec.Name, ps.Name, secret)
			}
		}
		if ps.Playbook, err = td.render(ps.Playbook); err != nil {
			return ProjectConfig{}, fmt.Errorf("project %q: playbook %q: playbook: %w", spec.Name, ps.Name, err)
		}
		if ps.Inventory, err = td.render(ps.Inventory); err != nil {
			return ProjectConfig{}, fmt.Errorf("project %q: playbook %q: inventory: %w", spec.Name, ps.Name, err)
		}
		if ps.Playbook == "" {
			return ProjectConfig{}, fmt.Errorf("project %q: playbook %q needs a playbook file", spec.Name, ps.Name)
		}
		if ps.Inventory == "" {
			return ProjectConfig{}, fmt.Errorf("project %q: playbook %q needs an inventory", spec.Name, ps.Name)
		}
		// Files declared by .strangsible.yml come from the git checkout, so
		// they must not be able to point at anything outside it.
		if _, err := CheckedProjectPath(path, t.WorkingDir, ps.Playbook,
			fmt.Sprintf("project %q: playbook %q: playbook", spec.Name, ps.Name)); err != nil {
			return ProjectConfig{}, err
		}
		if _, err := CheckedProjectPath(path, t.WorkingDir, ps.Inventory,
			fmt.Sprintf("project %q: playbook %q: inventory", spec.Name, ps.Name)); err != nil {
			return ProjectConfig{}, err
		}

		pbSchedule, err := resolveSchedule(ps.Schedule, td,
			fmt.Sprintf("project %q: playbook %q", spec.Name, ps.Name))
		if err != nil {
			return ProjectConfig{}, err
		}
		if pbSchedule == "" {
			pbSchedule = targetSchedule
		}
		pbJitter, err := resolveJitter(ps.ScheduleJitter, td,
			fmt.Sprintf("project %q: playbook %q", spec.Name, ps.Name))
		if err != nil {
			return ProjectConfig{}, err
		}
		if pbJitter == nil {
			pbJitter = targetJitter
		}
		options, err := resolveOptions(overlay(file.Options, ps.Options), spec)
		if err != nil {
			return ProjectConfig{}, fmt.Errorf("project %q: playbook %q: %w", spec.Name, ps.Name, err)
		}
		t.Playbooks = append(t.Playbooks, PlaybookConfig{
			Name:           ps.Name,
			ProjectName:    spec.Name,
			ProjectPath:    path,
			Playbook:       ps.Playbook,
			Inventory:      ps.Inventory,
			Schedule:       pbSchedule,
			ScheduleJitter: pbJitter,
			WorkingDir:     t.WorkingDir,
			Secrets:        ps.Secrets,
			ExternalFacts:  ps.ExternalFacts,
			Options:        options,
		})
	}
	return t, nil
}

// templateData holds the template variables available in the .strangsible.yml
// fields of a project: the vars declared for the project in project.yml,
// plus the built-in Name and Branch.
type templateData map[string]string

// newTemplateData builds the template data for one project load: the
// project's vars from project.yml first, then the runtime vars (such as the
// tracked ref) and finally the built-in Name, so the dynamic values win.
// Branch is always present so projects without a tracked ref still render
// it (as empty), keeping the pre-vars behavior of the built-ins.
func newTemplateData(spec ProjectSpec, vars map[string]string) templateData {
	td := templateData{"Branch": ""}
	for k, v := range spec.Vars {
		td[k] = v
	}
	for k, v := range vars {
		td[k] = v
	}
	td["Name"] = spec.Name
	return td
}

// render substitutes the template variables of d in s. Strings without
// template actions pass through unchanged. Unknown variables are an error.
func (d templateData) render(s string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	// missingkey=error keeps the fail-fast behavior of the former struct
	// data: an unknown variable is a load error, not an empty string.
	tmpl, err := template.New("strangsible").Option("missingkey=error").Parse(s)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, d); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// resolveSchedule validates a project or playbook level robfig/cron v3
// schedule. It may be templated in git-backed projects, so a branch can select a
// different cadence.
func resolveSchedule(scheduleSpec string, td templateData, where string) (string, error) {
	raw, err := td.render(scheduleSpec)
	if err != nil {
		return "", fmt.Errorf("%s: schedule: %w", where, err)
	}
	if raw == "" {
		return "", nil
	}
	if err := parseSchedule(raw); err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	return raw, nil
}

// resolveJitter validates a project or playbook level schedule_jitter window.
// Like schedule it may be templated, so a branch can select a different
// window. An empty value means unset (inherit the next level down); 0s
// disables jittering; a negative duration is rejected.
func resolveJitter(jitterSpec string, td templateData, where string) (*time.Duration, error) {
	raw, err := td.render(jitterSpec)
	if err != nil {
		return nil, fmt.Errorf("%s: schedule_jitter: %w", where, err)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: schedule_jitter: %w", where, err)
	}
	if d < 0 {
		return nil, fmt.Errorf("%s: schedule_jitter must not be negative (got %q)", where, raw)
	}
	return &d, nil
}

// validPlaybookName rejects path separators and other characters that would
// make the name unsafe as a URL segment, an SSH-scope or a host-key file
// suffix.
func validPlaybookName(name string) bool {
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return name != ""
}

// ValidSecretName reports whether name is safe as a secret name: it is used as
// a strangsible_secrets key in Ansible, a URL path segment and a database key, so
// it follows the same rules as a playbook name.
func ValidSecretName(name string) bool {
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return name != ""
}

// overlay returns base with every field of over that is set copied over. A
// string is set when non-empty, a slice when non-empty, a pointer when
// non-nil; everything else (an explicit false or 0 behind a pointer) is set.
// Struct fields merge recursively, so a nested block in over replaces only
// the fields it names. This is the single rule behind the options, SSH and
// certificate merges below.
func overlay[T any](base, over T) T {
	bv, ov := reflect.ValueOf(base), reflect.ValueOf(over)
	out := reflect.New(bv.Type()).Elem()
	out.Set(bv)
	for i := 0; i < ov.NumField(); i++ {
		fv := ov.Field(i)
		if !fieldSet(fv) {
			continue
		}
		bf := out.Field(i)
		switch fv.Kind() {
		case reflect.Pointer:
			if bf.IsNil() {
				bf.Set(fv)
			} else {
				merged := reflect.New(fv.Type().Elem())
				merged.Elem().Set(reflect.ValueOf(overlay(bf.Elem().Interface(), fv.Elem().Interface())))
				bf.Set(merged)
			}
		case reflect.Struct:
			bf.Set(reflect.ValueOf(overlay(bf.Interface(), fv.Interface())))
		default:
			bf.Set(fv)
		}
	}
	return out.Interface().(T)
}

// fieldSet reports whether a spec field is set in the overlay sense.
func fieldSet(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return v.String() != ""
	case reflect.Slice:
		return v.Len() > 0
	case reflect.Pointer:
		return !v.IsNil()
	default:
		return true
	}
}

// DefaultConnection is the connection plugin every playbook runs with. It is
// the bridge into the process's Go SSH multiplexer, so no playbook ever
// shells out to the ssh, sftp or rsync binaries.
const DefaultConnection = "strangsible_ssh"

// resolveOptions turns a YAML options block into concrete values and applies
// the SSH defaults. Every playbook is resolved to a complete SSH
// configuration, even without an ssh block, because the strangsible_ssh
// connection is always used. Credentials and host-key material are named
// only through labels declared in the project's project.yml (ps); an unknown
// label is a load error. Host-key trust decisions live in the database,
// scoped per project, so only the known_hosts and ca policies need file
// paths, and those come from the referenced ssh.host_cas entry.
func resolveOptions(spec OptionsSpec, ps ProjectSpec) (PlaybookOptions, error) {
	o := PlaybookOptions{
		User:                   spec.User,
		Connection:             spec.Connection,
		Become:                 or(spec.Become, false),
		BecomeMethod:           spec.BecomeMethod,
		BecomeUser:             spec.BecomeUser,
		BecomePasswordFile:     spec.BecomePasswordFile,
		ConnectionPasswordFile: spec.ConnectionPasswordFile,
		VaultPasswordFile:      spec.VaultPasswordFile,
	}
	if o.Connection == "" {
		o.Connection = DefaultConnection
	}

	s := SSHSpec{}
	if spec.SSH != nil {
		s = *spec.SSH
	}
	o.SSH = SSHConfig{
		Enabled:       true,
		User:          s.User,
		Port:          or(s.Port, 0),
		UseAgent:      or(s.UseAgent, false),
		Password:      s.Password,
		HostKeyPolicy: s.HostKeyPolicy,
	}
	if o.SSH.User == "" {
		o.SSH.User = o.User
	}
	if o.SSH.Port == 0 {
		o.SSH.Port = 22
	}
	if o.SSH.HostKeyPolicy == "" {
		o.SSH.HostKeyPolicy = PolicyAPI
	}
	if !o.SSH.HostKeyPolicy.Valid() {
		return o, fmt.Errorf("ssh.host_key_policy must be one of %s, %s, %s, %s, %s (got %q)",
			PolicyAPI, PolicyKnownHosts, PolicyCA, PolicyAuto, PolicyInsecure, o.SSH.HostKeyPolicy)
	}

	if s.PrivateKey != "" {
		key, ok := lookupSSHKey(ps.SSH.StaticKeys, s.PrivateKey)
		if !ok {
			return o, fmt.Errorf("ssh.private_key %q is not declared in project.yml ssh.static_keys", s.PrivateKey)
		}
		o.SSH.PrivateKeyFile = key.PrivateKeyFile
		o.SSH.PrivateKeyPassphrase = key.Passphrase
	}

	if s.HostKey != "" {
		hk, ok := lookupSSHHostKey(ps.SSH.HostCAs, s.HostKey)
		if !ok {
			return o, fmt.Errorf("ssh.host_key %q is not declared in project.yml ssh.host_cas", s.HostKey)
		}
		o.SSH.KnownHostsFile = hk.KnownHostsFile
		o.SSH.CAFiles = append([]string(nil), hk.CAFiles...)
	}
	switch o.SSH.HostKeyPolicy {
	case PolicyKnownHosts:
		if o.SSH.KnownHostsFile == "" {
			return o, fmt.Errorf("ssh.host_key_policy %s requires ssh.host_key referencing an ssh.host_cas entry with a known_hosts_file", PolicyKnownHosts)
		}
	case PolicyCA:
		if len(o.SSH.CAFiles) == 0 {
			return o, fmt.Errorf("ssh.host_key_policy %s requires ssh.host_key referencing an ssh.host_cas entry with ca_files", PolicyCA)
		}
	default:
		if s.HostKey != "" {
			return o, fmt.Errorf("ssh.host_key is only used by the %s and %s policies (got %q)",
				PolicyKnownHosts, PolicyCA, o.SSH.HostKeyPolicy)
		}
	}

	if s.Certificate != "" {
		certSpec, ok := lookupSSHCertificate(ps.SSH.UserCAs, s.Certificate)
		if !ok {
			return o, fmt.Errorf("ssh.certificate %q is not declared in project.yml ssh.user_cas", s.Certificate)
		}
		cert, err := resolveCertificate(certSpec)
		if err != nil {
			return o, fmt.Errorf("ssh.certificate %q: %w", s.Certificate, err)
		}
		if s.PrivateKey != "" {
			return o, errors.New("ssh.certificate uses an ephemeral subject key and does not take ssh.private_key")
		}
		if o.SSH.UseAgent {
			return o, errors.New("ssh.certificate does not support ssh.use_agent")
		}
		// Certificate mode generates an ephemeral subject key per refresh; no
		// static key file is loaded.
		o.SSH.PrivateKeyFile = ""
		o.SSH.PrivateKeyPassphrase = ""
		o.SSH.Certificate = &cert
	}
	return o, nil
}

// lookupSSHKey returns the static ssh key entry with the given name.
func lookupSSHKey(keys []SSHKeySpec, name string) (SSHKeySpec, bool) {
	for _, key := range keys {
		if key.Name == name {
			return key, true
		}
	}
	return SSHKeySpec{}, false
}

// lookupSSHCertificate returns the ssh.user_cas entry with the given name.
func lookupSSHCertificate(certs []SSHCertificateSpec, name string) (SSHCertificateSpec, bool) {
	for _, cert := range certs {
		if cert.Name == name {
			return cert, true
		}
	}
	return SSHCertificateSpec{}, false
}

// lookupSSHHostKey returns the ssh.host_cas entry with the given name.
func lookupSSHHostKey(hostKeys []SSHHostKeySpec, name string) (SSHHostKeySpec, bool) {
	for _, hk := range hostKeys {
		if hk.Name == name {
			return hk, true
		}
	}
	return SSHHostKeySpec{}, false
}

// resolveCertificate converts a certificate authority declared in project.yml
// into the runtime configuration of one playbook. Its validation (backend,
// TTL bounds, file existence) already happened when project.yml was loaded.
func resolveCertificate(spec SSHCertificateSpec) (CertificateConfig, error) {
	ttl, err := time.ParseDuration(spec.TTL)
	if err != nil {
		return CertificateConfig{}, fmt.Errorf("ttl %q is not a duration: %w", spec.TTL, err)
	}
	c := CertificateConfig{
		Backend:     spec.Backend,
		TTL:         ttl,
		Principals:  append([]string(nil), spec.Principals...),
		KeyIDPrefix: spec.KeyIDPrefix,
	}
	switch spec.Backend {
	case CertificateInternal:
		c.Internal = InternalCAConfig{CAKeyFile: spec.Internal.CAKeyFile}
	case CertificateVault:
		v := spec.Vault
		c.Vault = VaultCertificateConfig{
			Addr:         v.Addr,
			Namespace:    v.Namespace,
			Mount:        v.Mount,
			Role:         v.Role,
			AuthMount:    v.AuthMount,
			RoleID:       v.RoleID,
			RoleIDFile:   v.RoleIDFile,
			SecretID:     v.SecretID,
			SecretIDFile: v.SecretIDFile,
			CACertFile:   v.CACertFile,
		}
	}
	return c, nil
}

// or returns the pointed-to value when p is non-nil, otherwise fallback.
func or[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}
