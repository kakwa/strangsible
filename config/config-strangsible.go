package cfg

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// ProjectConfig is one Ansible project.
type ProjectConfig struct {
	Name           string
	Path           string
	Git            GitConfig
	Retention      RetentionConfig
	HostCleanup    HostCleanupConfig
	WorkingDir     string
	Schedule       string
	ScheduleJitter *time.Duration
	Playbooks      []PlaybookConfig
	Vars           map[string]string
	Env            map[string]string
	SSHKeys        []SSHKeySpec
	UserCAs        []SSHCertificateSpec
	HostCAs        []SSHHostKeySpec
	Roles          map[string]string
}

// Playbook returns the named playbook of the project.
func (t ProjectConfig) Playbook(name string) (PlaybookConfig, bool) {
	return lookupByName(t.Playbooks, name, func(pb PlaybookConfig) string { return pb.Name })
}

// projectFile is the on-disk shape of strangsible.yml.
type projectFile struct {
	WorkingDir     string            `yaml:"working_dir,omitempty"`
	Options        OptionsSpec       `yaml:"options,omitempty"`
	Env            map[string]string `yaml:"env,omitempty"`
	Schedule       string            `yaml:"schedule,omitempty"`
	ScheduleJitter string            `yaml:"schedule_jitter,omitempty"`
	Playbooks      []PlaybookSpec    `yaml:"playbooks"`
}

// PlaybookSpec is one entry of the playbooks list in .strangsible.yml.
type PlaybookSpec struct {
	Name           string            `yaml:"name"`
	Playbook       string            `yaml:"playbook"`
	Inventory      string            `yaml:"inventory"`
	Schedule       string            `yaml:"schedule,omitempty"`
	ScheduleJitter string            `yaml:"schedule_jitter,omitempty"`
	ExternalFacts  bool              `yaml:"external_facts,omitempty"`
	Env            map[string]string `yaml:"env,omitempty"`
	Options        OptionsSpec       `yaml:"options,omitempty"`
}

// OptionsSpec is the `options` block.
type OptionsSpec struct {
	User                   string   `yaml:"user,omitempty"`
	Connection             string   `yaml:"connection,omitempty"`
	Become                 *bool    `yaml:"become,omitempty"`
	BecomeMethod           string   `yaml:"become_method,omitempty"`
	BecomeUser             string   `yaml:"become_user,omitempty"`
	BecomePasswordFile     string   `yaml:"become_password_file,omitempty"`
	ConnectionPasswordFile string   `yaml:"connection_password_file,omitempty"`
	VaultPasswordFile      string   `yaml:"vault_password_file,omitempty"`
	VaultIDs               []string `yaml:"vault_ids,omitempty"`
	ForceHandlers          *bool    `yaml:"force_handlers,omitempty"`
	Check                  *bool    `yaml:"check,omitempty"`
	Forks                  *int     `yaml:"forks,omitempty"`
	Limit                  string   `yaml:"limit,omitempty"`
	StartAtTask            string   `yaml:"start_at_task,omitempty"`
	Tags                   []string `yaml:"tags,omitempty"`
	SkipTags               []string `yaml:"skip_tags,omitempty"`
	ExtraVars              []string `yaml:"extra_vars,omitempty"`
	ModulePath             []string `yaml:"module_path,omitempty"`
	SSH                    *SSHSpec `yaml:"ssh,omitempty"`
}

// SSHSpec is the YAML shape of the SSH transport options.
type SSHSpec struct {
	Enabled       *bool         `yaml:"enabled,omitempty"`
	User          string        `yaml:"user,omitempty"`
	Port          *int          `yaml:"port,omitempty"`
	PrivateKey    string        `yaml:"private_key,omitempty"`
	UseAgent      *bool         `yaml:"use_agent,omitempty"`
	Password      string        `yaml:"password,omitempty"`
	HostKeyPolicy HostKeyPolicy `yaml:"host_key_policy,omitempty"`
	HostKey       string        `yaml:"host_key,omitempty"`
	Certificate   string        `yaml:"certificate,omitempty"`
}

// PlaybookOptions holds the resolved Ansible and SSF options of one playbook.
type PlaybookOptions struct {
	User                   string
	Connection             string
	Become                 bool
	BecomeMethod           string
	BecomeUser             string
	BecomePasswordFile     string
	ConnectionPasswordFile string
	VaultPasswordFile      string
	VaultIDs               []string
	ForceHandlers          bool
	Check                  bool
	Forks                  int
	Limit                  string
	StartAtTask            string
	Tags                   []string
	SkipTags               []string
	ExtraVars              []string
	ModulePath             []string
	SSH                    SSHConfig
}

// PlaybookConfig is a validated, resolved entry of a project's playbooks list.
type PlaybookConfig struct {
	Name           string
	ProjectName    string
	ProjectPath    string
	Playbook       string
	Inventory      string
	WorkingDir     string
	Schedule       string
	ScheduleJitter *time.Duration
	ExternalFacts  bool
	Env            map[string]string
	Options        PlaybookOptions
}

// SSHKey identifies this playbook's SSH manager.
func (p PlaybookConfig) SSHKey() string {
	return p.ProjectName + "/" + p.Name
}

// PlaybookPath resolves the playbook file against WorkingDir.
func (p PlaybookConfig) PlaybookPath() string { return resolveAbsPath(p.WorkingDir, p.Playbook) }

// InventoryPath resolves the inventory against WorkingDir.
func (p PlaybookConfig) InventoryPath() string { return resolveAbsPath(p.WorkingDir, p.Inventory) }

// ArgsWithLimit builds the argument list for one run, restricting Ansible to a host pattern with
// --limit.
func (p PlaybookConfig) ArgsWithLimit(check bool, limit string) []string {
	args := []string{"--diff", "-i", p.Inventory}
	if check || p.Options.Check {
		args = append(args, "--check")
	}
	appendOpt := func(flag, val string) {
		if val != "" {
			args = append(args, flag, val)
		}
	}
	if limit == "" {
		limit = p.Options.Limit
	}
	appendOpt("--limit", limit)
	appendOpt("--connection", p.Options.Connection)
	appendOpt("-u", p.Options.User)
	if p.Options.Become {
		args = append(args, "-b")
		appendOpt("--become-method", p.Options.BecomeMethod)
		appendOpt("--become-user", p.Options.BecomeUser)
		appendOpt("--become-password-file", p.Options.BecomePasswordFile)
	}
	appendOpt("--connection-password-file", p.Options.ConnectionPasswordFile)
	appendOpt("--vault-password-file", p.Options.VaultPasswordFile)
	for _, id := range p.Options.VaultIDs {
		appendOpt("--vault-id", id)
	}
	if p.Options.ForceHandlers {
		args = append(args, "--force-handlers")
	}
	if p.Options.Forks > 0 {
		args = append(args, "--forks", strconv.Itoa(p.Options.Forks))
	}
	appendOpt("--start-at-task", p.Options.StartAtTask)
	for _, tag := range p.Options.Tags {
		appendOpt("--tags", tag)
	}
	for _, tag := range p.Options.SkipTags {
		appendOpt("--skip-tags", tag)
	}
	for _, ev := range p.Options.ExtraVars {
		appendOpt("--extra-vars", ev)
	}
	for _, mp := range p.Options.ModulePath {
		appendOpt("--module-path", mp)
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

// LoadProject reads and validates the .strangsible.yml at path.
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
	projectEnv, err := resolveEnv(file.Env, td, fmt.Sprintf("project %q", spec.Name))
	if err != nil {
		return ProjectConfig{}, err
	}
	t := newProjectConfig(spec, path)
	t.Schedule = targetSchedule
	t.ScheduleJitter = targetJitter
	t.Env = projectEnv
	if file.WorkingDir != "" {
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

		pbWhere := fmt.Sprintf("project %q: playbook %q", spec.Name, ps.Name)
		if ps.Playbook, err = renderRequiredPath(td, path, t.WorkingDir, ps.Playbook, pbWhere, "playbook", "a playbook file"); err != nil {
			return ProjectConfig{}, err
		}
		if ps.Inventory, err = renderRequiredPath(td, path, t.WorkingDir, ps.Inventory, pbWhere, "inventory", "an inventory"); err != nil {
			return ProjectConfig{}, err
		}

		pbSchedule, err := resolveSchedule(ps.Schedule, td, pbWhere)
		if err != nil {
			return ProjectConfig{}, err
		}
		if pbSchedule == "" {
			pbSchedule = targetSchedule
		}
		pbJitter, err := resolveJitter(ps.ScheduleJitter, td, pbWhere)
		if err != nil {
			return ProjectConfig{}, err
		}
		if pbJitter == nil {
			pbJitter = targetJitter
		}
		pbEnv, err := resolveEnv(ps.Env, td, pbWhere)
		if err != nil {
			return ProjectConfig{}, err
		}
		options, err := resolveOptions(mergeOptions(file.Options, ps.Options), spec)
		if err != nil {
			return ProjectConfig{}, fmt.Errorf("%s: %w", pbWhere, err)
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
			Env:            mergeEnv(projectEnv, pbEnv),
			Options:        options,
		})
	}
	return t, nil
}

// renderRequiredPath renders a templated path field, requires it to be non-empty,
// and ensures it stays inside the project checkout root.
func renderRequiredPath(td templateData, root, workdir, raw, where, field, noun string) (string, error) {
	rendered, err := td.render(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", where, field, err)
	}
	if rendered == "" {
		return "", fmt.Errorf("%s needs %s", where, noun)
	}
	if _, err := CheckedProjectPath(root, workdir, rendered, where+": "+field); err != nil {
		return "", err
	}
	return rendered, nil
}

// templateData holds the template variables of a project.
type templateData map[string]any

// newTemplateData builds template data for one load.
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

// render substitutes the template variables of d in s.
func (d templateData) render(s string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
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

// resolveSchedule renders and validates a project or playbook level cron v3 schedule.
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

// resolveJitter renders and validates a schedule_jitter window.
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

// resolveEnv validates environment variable names and renders their templated values.
func resolveEnv(raw map[string]string, td templateData, where string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return nil, fmt.Errorf("%s: invalid env variable name %q", where, k)
		}
		rendered, err := td.render(v)
		if err != nil {
			return nil, fmt.Errorf("%s: env[%q]: %w", where, k, err)
		}
		out[k] = rendered
	}
	return out, nil
}

// mergeEnv overlays playbook-level env entries on top of project-level ones.
func mergeEnv(base, over map[string]string) map[string]string {
	if len(base) == 0 && len(over) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// validName rejects path separators and unsafe characters.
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

// setIfNonEmpty copies src into *dst when src is non-empty.
func setIfNonEmpty[T ~string](dst *T, src T) {
	if src != "" {
		*dst = src
	}
}

// setIfNotNil copies src into *dst when src is non-nil.
func setIfNotNil[T any](dst **T, src *T) {
	if src != nil {
		*dst = src
	}
}

// setIfSliceNotNil copies src into *dst when src is non-nil (allowing an explicit empty slice to override).
func setIfSliceNotNil[T any](dst *[]T, src []T) {
	if src != nil {
		*dst = src
	}
}

// mergeOptions overlays a project-level options block on the file-level one.
func mergeOptions(base, over OptionsSpec) OptionsSpec {
	out := base
	setIfNonEmpty(&out.User, over.User)
	setIfNonEmpty(&out.Connection, over.Connection)
	setIfNotNil(&out.Become, over.Become)
	setIfNonEmpty(&out.BecomeMethod, over.BecomeMethod)
	setIfNonEmpty(&out.BecomeUser, over.BecomeUser)
	setIfNonEmpty(&out.BecomePasswordFile, over.BecomePasswordFile)
	setIfNonEmpty(&out.ConnectionPasswordFile, over.ConnectionPasswordFile)
	setIfNonEmpty(&out.VaultPasswordFile, over.VaultPasswordFile)
	setIfSliceNotNil(&out.VaultIDs, over.VaultIDs)
	setIfNotNil(&out.ForceHandlers, over.ForceHandlers)
	setIfNotNil(&out.Check, over.Check)
	setIfNotNil(&out.Forks, over.Forks)
	setIfNonEmpty(&out.Limit, over.Limit)
	setIfNonEmpty(&out.StartAtTask, over.StartAtTask)
	setIfSliceNotNil(&out.Tags, over.Tags)
	setIfSliceNotNil(&out.SkipTags, over.SkipTags)
	setIfSliceNotNil(&out.ExtraVars, over.ExtraVars)
	setIfSliceNotNil(&out.ModulePath, over.ModulePath)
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
	setIfNotNil(&out.Enabled, over.Enabled)
	setIfNonEmpty(&out.User, over.User)
	setIfNotNil(&out.Port, over.Port)
	setIfNonEmpty(&out.PrivateKey, over.PrivateKey)
	setIfNotNil(&out.UseAgent, over.UseAgent)
	setIfNonEmpty(&out.Password, over.Password)
	setIfNonEmpty(&out.HostKeyPolicy, over.HostKeyPolicy)
	setIfNonEmpty(&out.HostKey, over.HostKey)
	setIfNonEmpty(&out.Certificate, over.Certificate)
	return &out
}

// DefaultConnection is the default connection plugin.
const DefaultConnection = "strangsible_ssh"

// resolveOptions turns a YAML options block into concrete values.
func resolveOptions(spec OptionsSpec, ps ProjectSpec) (PlaybookOptions, error) {
	if spec.Forks != nil && *spec.Forks <= 0 {
		return PlaybookOptions{}, fmt.Errorf("options.forks must be >= 1 (got %d)", *spec.Forks)
	}
	o := PlaybookOptions{
		User:                   spec.User,
		Connection:             spec.Connection,
		Become:                 or(spec.Become, false),
		BecomeMethod:           spec.BecomeMethod,
		BecomeUser:             spec.BecomeUser,
		BecomePasswordFile:     spec.BecomePasswordFile,
		ConnectionPasswordFile: spec.ConnectionPasswordFile,
		VaultPasswordFile:      spec.VaultPasswordFile,
		VaultIDs:               append([]string(nil), spec.VaultIDs...),
		ForceHandlers:          or(spec.ForceHandlers, false),
		Check:                  or(spec.Check, false),
		Forks:                  or(spec.Forks, 0),
		Limit:                  spec.Limit,
		StartAtTask:            spec.StartAtTask,
		Tags:                   append([]string(nil), spec.Tags...),
		SkipTags:               append([]string(nil), spec.SkipTags...),
		ExtraVars:              append([]string(nil), spec.ExtraVars...),
		ModulePath:             append([]string(nil), spec.ModulePath...),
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

// resolveCertificate converts a CA into a playbook runtime config.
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
