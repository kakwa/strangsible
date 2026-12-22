package cfg

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	// WorkingDir is the directory the playbooks run from; Ansible resolves ansible.cfg, relative paths
	// and roles relative to it. Defaults to Path.
	WorkingDir string

	// Schedule is the project-level default for jobs without their own (empty inherits server.yml's
	// schedule). ScheduleJitter is the project-level window inherited by such jobs; nil inherits the server's.
	Schedule       string
	ScheduleJitter *time.Duration
	// Playbooks are the resolved, ordered jobs of this project.
	Playbooks []PlaybookConfig
	// Vars are the template variables declared for the project in
	// project.yml, available in its .strangsible.yml templates.
	Vars map[string]string
	// SSHKeys are the resolved static keys to load into the db at startup. PrivateKeyFile holds the
	// resolved absolute path when the key was declared with a file.
	SSHKeys []SSHKeySpec
	// UserCAs are the resolved user certificate authorities the project's
	// .strangsible.yml references by name through ssh.certificate.
	UserCAs []SSHCertificateSpec
	// HostCAs are the resolved host-key verification sources the project's
	// .strangsible.yml references by name through ssh.host_key.
	HostCAs []SSHHostKeySpec
	// Roles are the project-scoped group-to-role mappings from the project's project.yml entry, applied
	// on top of the server's auth.roles when resolving a user's role for this project.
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

// projectFile is the on-disk shape of a .strangsible.yml. Strict decoding rejects the old flat format
// (file names list plus project-wide inventory) as well as misspelled keys.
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
	// ScheduleJitter is the window over which runs sharing this schedule are spread. It overrides the
	// project-level window; 0s disables jittering for this job.
	ScheduleJitter string `yaml:"schedule_jitter,omitempty"`
	// ExternalFacts, when true, injects every project host's facts into the run under the external_fact
	// variable keyed by host name, so one playbook can consume another host's facts.
	ExternalFacts bool `yaml:"external_facts,omitempty"`
	// Options override the project-level `options` defaults for this job.
	Options OptionsSpec `yaml:"options,omitempty"`
}

// OptionsSpec is the `options` block, as project-level defaults and per-playbook override. Pointer
// scalars distinguish "unset" from false/0 so defaults can be overridden explicitly.
type OptionsSpec struct {
	User string `yaml:"user,omitempty"`
	// Connection is the Ansible connection plugin for the run; it defaults to strangsible_ssh, the bridge
	// into the process's SSH multiplexer. Other values (e.g. local) pass through as-is.
	Connection             string   `yaml:"connection,omitempty"`
	Become                 *bool    `yaml:"become,omitempty"`
	BecomeMethod           string   `yaml:"become_method,omitempty"`
	BecomeUser             string   `yaml:"become_user,omitempty"`
	BecomePasswordFile     string   `yaml:"become_password_file,omitempty"`
	ConnectionPasswordFile string   `yaml:"connection_password_file,omitempty"`
	VaultPasswordFile      string   `yaml:"vault_password_file,omitempty"`
	SSH                    *SSHSpec `yaml:"ssh,omitempty"`
}

// SSHSpec is the YAML shape of the SSH transport options: a semi-trusted repo names credentials and host-key sources only via labels
// declared in project.yml's ssh block (static_keys, user_cas, host_cas), never a file path; unknown labels fail on load.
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
	// HostKey is the name of an ssh.host_cas entry in project.yml; the known_hosts and ca
	// policies read their verification material from it.
	HostKey string `yaml:"host_key,omitempty"`
	// Certificate is the name of an ssh.user_cas entry in project.yml,
	// enabling short-lived user certificates.
	Certificate string `yaml:"certificate,omitempty"`
}

// PlaybookOptions holds the resolved Ansible and SSH options of one playbook.
type PlaybookOptions struct {
	User string
	// Connection is the Ansible connection plugin for the run, always set: it defaults to the
	// strangsible_ssh bridge into the process's SSH multiplexer.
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
	// Schedule is the resolved robfig/cron v3 expression (empty inherits server.yml's). ScheduleJitter is the
	// resolved spread window; nil inherits the project's (ultimately the server's), 0s disables jittering.
	Schedule       string
	ScheduleJitter *time.Duration
	// ExternalFacts, when true, makes the worker inject every project host's facts into the run under
	// the external_fact variable, keyed by host name.
	ExternalFacts bool
	// Options are the merged project-level and per-playbook options.
	Options PlaybookOptions
}

// SSHKey identifies this playbook's SSH manager; managers are scoped per job so different playbooks can
// use different credentials and host-key policies, and the host-key approval API uses the same key.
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

// ArgsWithLimit builds the argument list for one run, restricting Ansible to a host pattern with
// --limit; the pattern is passed as a separate argv element, never through a shell.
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
)

// Valid reports whether b is a supported certificate backend.
func (b CertificateBackend) Valid() bool {
	return b == CertificateInternal
}

// CertificateConfig is the resolved certificate configuration of one playbook.
type CertificateConfig struct {
	Backend     CertificateBackend
	TTL         time.Duration
	Principals  []string
	KeyIDPrefix string
	Internal    InternalCAConfig
}

// InternalCAConfig is the resolved local-CA certificate configuration.
type InternalCAConfig struct {
	CAKeyFile string
}

// SSHConfig configures the persistent SSH connections owned by the Go process
// for one playbook.
type SSHConfig struct {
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

// LoadProject reads and validates the .strangsible.yml at path. working_dir, playbook, inventory, schedule and schedule_jitter are Go templates
// over the project's vars (spec.Vars), built-in Name and Branch (tracked ref, passed on reload after a git sync), and secrets ({{ .Secrets.<name> }}; nil/empty makes any reference a load error).
func LoadProject(spec ProjectSpec, path string, vars, secrets map[string]string) (ProjectConfig, error) {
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

	td := newTemplateData(spec, vars, secrets)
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
		if !validName(ps.Name) {
			return ProjectConfig{}, fmt.Errorf("project %q: invalid playbook name %q (use letters, digits, '.', '_' or '-')", spec.Name, ps.Name)
		}
		if _, dup := seen[ps.Name]; dup {
			return ProjectConfig{}, fmt.Errorf("project %q: duplicate playbook name %q", spec.Name, ps.Name)
		}
		seen[ps.Name] = struct{}{}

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
		options, err := resolveOptions(mergeOptions(file.Options, ps.Options), spec)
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
			ExternalFacts:  ps.ExternalFacts,
			Options:        options,
		})
	}
	return t, nil
}

// templateData holds the template variables for a project's .strangsible.yml fields: the project's vars
// from project.yml plus built-in Name, Branch and stored secrets ({{ .Secrets.<name> }}).
type templateData map[string]any

// newTemplateData builds template data for one load: project vars first, then runtime vars (e.g. the tracked ref), then built-in Name, so dynamic values win.
// Branch is always present (empty without a tracked ref); secrets is always present, so an unstored {{ .Secrets.<name> }} fails with missingkey, not a panic.
func newTemplateData(spec ProjectSpec, vars, secrets map[string]string) templateData {
	td := templateData{"Branch": ""}
	for k, v := range spec.Vars {
		td[k] = v
	}
	for k, v := range vars {
		td[k] = v
	}
	td["Name"] = spec.Name
	if secrets == nil {
		secrets = map[string]string{}
	}
	td["Secrets"] = secrets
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

// resolveSchedule validates a project or playbook level robfig/cron v3 schedule. In git-backed projects it may be
// templated, so a branch can select a different cadence.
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

// resolveJitter validates a project or playbook schedule_jitter window; like schedule it may be
// templated. Empty means unset (inherit); 0s disables jittering; a negative duration is rejected.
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

// validName rejects path separators and characters unsafe in a URL segment, SSH-scope, host-key
// file suffix or secret key.
func validName(name string) bool {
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

// ValidSecretName reports whether name is safe as a {{ .Secrets.<name> }} key, a URL path segment and a database key.
func ValidSecretName(name string) bool { return validName(name) }

// mergeOptions overlays a project-level options block on the file-level one: every field set in over
// (non-empty string, non-nil pointer) wins; the ssh block merges recursively.
func mergeOptions(base, over OptionsSpec) OptionsSpec {
	out := base
	if over.User != "" {
		out.User = over.User
	}
	if over.Connection != "" {
		out.Connection = over.Connection
	}
	if over.Become != nil {
		out.Become = over.Become
	}
	if over.BecomeMethod != "" {
		out.BecomeMethod = over.BecomeMethod
	}
	if over.BecomeUser != "" {
		out.BecomeUser = over.BecomeUser
	}
	if over.BecomePasswordFile != "" {
		out.BecomePasswordFile = over.BecomePasswordFile
	}
	if over.ConnectionPasswordFile != "" {
		out.ConnectionPasswordFile = over.ConnectionPasswordFile
	}
	if over.VaultPasswordFile != "" {
		out.VaultPasswordFile = over.VaultPasswordFile
	}
	if over.SSH != nil {
		if out.SSH == nil {
			out.SSH = over.SSH
		} else {
			out.SSH = mergeSSH(*out.SSH, *over.SSH)
		}
	}
	return out
}

// mergeSSH overlays the playbook-level ssh block on the project-level one.
func mergeSSH(base, over SSHSpec) *SSHSpec {
	out := base
	if over.Enabled != nil {
		out.Enabled = over.Enabled
	}
	if over.User != "" {
		out.User = over.User
	}
	if over.Port != nil {
		out.Port = over.Port
	}
	if over.PrivateKey != "" {
		out.PrivateKey = over.PrivateKey
	}
	if over.UseAgent != nil {
		out.UseAgent = over.UseAgent
	}
	if over.Password != "" {
		out.Password = over.Password
	}
	if over.HostKeyPolicy != "" {
		out.HostKeyPolicy = over.HostKeyPolicy
	}
	if over.HostKey != "" {
		out.HostKey = over.HostKey
	}
	if over.Certificate != "" {
		out.Certificate = over.Certificate
	}
	return &out
}

// DefaultConnection is the connection plugin every playbook runs with: the bridge into the process's
// Go SSH multiplexer, so no playbook ever shells out to the ssh, sftp or rsync binaries.
const DefaultConnection = "strangsible_ssh"

// resolveOptions turns a YAML options block into concrete values, applying SSH defaults: every playbook resolves to a complete SSH configuration (strangsible_ssh is always used). Credentials
// and host-key material are named only via labels in project.yml (ps; unknown labels are load errors); host-key trust lives in the db per project, so only known_hosts/ca policies need paths.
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
		key, ok := lookupByName(ps.SSH.StaticKeys, s.PrivateKey, sshKeyName)
		if !ok {
			return o, fmt.Errorf("ssh.private_key %q is not declared in project.yml ssh.static_keys", s.PrivateKey)
		}
		o.SSH.PrivateKeyFile = key.PrivateKeyFile
		o.SSH.PrivateKeyPassphrase = key.Passphrase
	}

	if s.HostKey != "" {
		hk, ok := lookupByName(ps.SSH.HostCAs, s.HostKey, sshHostKeyName)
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
		certSpec, ok := lookupByName(ps.SSH.UserCAs, s.Certificate, sshCertName)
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

// lookupByName returns the first item whose key equals name.
func lookupByName[T any](items []T, name string, key func(T) string) (T, bool) {
	for _, item := range items {
		if key(item) == name {
			return item, true
		}
	}
	var zero T
	return zero, false
}

func sshKeyName(k SSHKeySpec) string          { return k.Name }
func sshCertName(c SSHCertificateSpec) string { return c.Name }
func sshHostKeyName(h SSHHostKeySpec) string  { return h.Name }

// resolveCertificate converts a CA declared in project.yml into one playbook's runtime config; its validation (backend, TTL
// bounds, file existence) already happened when project.yml was loaded.
func resolveCertificate(spec SSHCertificateSpec) (CertificateConfig, error) {
	ttl, err := time.ParseDuration(spec.TTL)
	if err != nil {
		return CertificateConfig{}, fmt.Errorf("ttl %q is not a duration: %w", spec.TTL, err)
	}
	return CertificateConfig{
		Backend:     spec.Backend,
		TTL:         ttl,
		Principals:  append([]string(nil), spec.Principals...),
		KeyIDPrefix: spec.KeyIDPrefix,
		Internal:    InternalCAConfig{CAKeyFile: spec.Internal.CAKeyFile},
	}, nil
}

// or returns the pointed-to value when p is non-nil, otherwise fallback.
func or[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}
