// Package config loads strangsible's runtime configuration from YAML files only (no environment
// variables): server.yml (process settings), project.yml (project inventory), .strangsible.yml (playbook jobs).
package cfg

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"
)

// ServerConfig is the content of server.yml.
type ServerConfig struct {
	// ListenAddr is the address the HTTP server listens on. Defaults to
	// ":8080".
	ListenAddr string `yaml:"listen_addr,omitempty"`
	// LogLevel is the log level: debug, info, warn or error. Defaults to
	// "info".
	LogLevel string `yaml:"log_level,omitempty"`
	// RiverLogs and DatabaseLogs hold the logging settings for the River queue and GORM SQL statements,
	// independent of LogLevel; both default to warn (errors and slow queries only).
	RiverLogs    LogsConfig `yaml:"river_logs,omitempty"`
	DatabaseLogs LogsConfig `yaml:"database_logs,omitempty"`
	// Schedule is the fallback schedule for jobs that do not set one in
	// .strangsible.yml, in robfig/cron v3 format. Defaults to @every 15m.
	Schedule string `yaml:"schedule,omitempty"`
	// ScheduleJitter is the window over which runs sharing a schedule are spread, each job getting a
	// stable offset derived from its name. 0s disables it; defaults to 5m.
	ScheduleJitter *time.Duration `yaml:"schedule_jitter,omitempty"`
	// Database configures the run-history database.
	Database DatabaseConfig `yaml:"database,omitempty"`
	// Workers is how many worker child processes the master spawns for playbook jobs; each owns one
	// embedded Ansible interpreter, so more workers allow more concurrent runs. Defaults to 1.
	Workers int `yaml:"workers,omitempty"`
	// Workdir is the base directory for runtime files (socket tree, sandbox manifests, scratch dirs,
	// plugins); relative paths resolve against server.yml's directory. Defaults to "workdir" there.
	Workdir string `yaml:"workdir,omitempty"`
	// ProblemDocsURL is the base of the docs that the API's problem (RFC 9457) error documents point
	// at (<problem_docs_url>#<anchor>). Defaults to the repo's docs/999-problems.md.
	ProblemDocsURL string `yaml:"problem_docs_url,omitempty"`
	// AuthDisable forces UI authentication off, for local/dev setups. Unless it is set, at least one
	// login backend (auth.local/ldap/oauth2.enabled) must be enabled or the server refuses to start.
	AuthDisable bool `yaml:"auth_disable,omitempty"`
	// Auth configures API authentication: login backends and role mappings.
	Auth AuthConfig `yaml:"auth,omitempty"`
	// Encryption holds the symmetric key used to encrypt secret values and SSH private keys at rest.
	// Optional: an absent block stores them in clear, the legacy behaviour.
	Encryption EncryptionConfig `yaml:"encryption,omitempty"`
	// Sandbox configures Landlock isolation of playbook runs, enabled by default: each worker is
	// pinned to one project and denied Ansible writes outside a per-worker scratch directory.
	Sandbox SandboxConfig `yaml:"sandbox,omitempty"`
	// Retention is the default run-history policy for projects that do
	// not declare their own. Disabled when both limits are zero.
	Retention RetentionConfig `yaml:"retention,omitempty"`
	// HostCleanup is the default policy for removing hosts that are no
	// longer in a project's inventory and have not been seen for a while.
	HostCleanup HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	// TLS configures HTTPS for the HTTP server. It is disabled unless
	// TLS.Enabled is set.
	TLS TLSConfig `yaml:"tls,omitempty"`
}

// WorkdirPath resolves Workdir to an absolute path: absolute values are used as-is, relative ones
// against server.yml's directory; an empty value defaults to its "workdir" subdirectory.
func (s *ServerConfig) WorkdirPath(serverPath string) string {
	dir := strings.TrimSpace(s.Workdir)
	if dir == "" {
		dir = "workdir"
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(serverPath), dir)
	}
	return filepath.Clean(dir)
}

// LogsConfig is a logging block of server.yml (river_logs, database_logs). Level is debug, info,
// warn (also warning) or error; at warn (default) only errors and slow queries are logged.
type LogsConfig struct {
	Level string `yaml:"level,omitempty"`
}

// TLSConfig enables HTTPS. When Enabled is true the certificate and key files are required and
// used; when false the server serves plain HTTP and the file settings are ignored.
type TLSConfig struct {
	// Enabled switches the HTTP server from plain HTTP to HTTPS. When true,
	// CertFile and KeyFile must both be set.
	Enabled bool `yaml:"enabled,omitempty"`
	// CertFile is the TLS certificate (PEM) the server presents. Required
	// when Enabled.
	CertFile string `yaml:"cert_file,omitempty"`
	// KeyFile is the private key (PEM) for CertFile. Required when Enabled.
	KeyFile string `yaml:"key_file,omitempty"`
}

// HostCleanupConfig controls automatic host removal: Delay is the minimum age of the last sight before removal (unset server delay
// defaults to 30d; negative is never-clean), Interval the cadence (server.yml only). Off when absent/empty; per-project blocks override verbatim.
type HostCleanupConfig struct {
	Interval time.Duration `yaml:"interval,omitempty"`
	Delay    time.Duration `yaml:"delay,omitempty"`
}

// Enabled reports whether automatic host cleanup is configured: a negative
// (never-clean) delay does not count.
func (h HostCleanupConfig) Enabled() bool { return h.Delay > 0 }

// RetentionConfig purges finished run history: MaxAge removes older runs, MaxCount keeps the newest N (purged when either rule selects).
// Unset server limits default to 180d / 10000, negative is never-clean. Interval is the cadence (server.yml only); off when absent/empty, per-project blocks override verbatim.
type RetentionConfig struct {
	Interval time.Duration `yaml:"interval,omitempty"`
	MaxAge   time.Duration `yaml:"max_age,omitempty"`
	MaxCount int           `yaml:"max_count,omitempty"`
}

// Enabled reports whether either retention rule is configured: a negative
// (never-clean) limit does not count.
func (r RetentionConfig) Enabled() bool {
	return r.MaxAge > 0 || r.MaxCount > 0
}

// SandboxConfig controls Landlock isolation between projects: a sandboxed worker reads only its own project, a limited set of system
// paths and ReadAllow, and executes only what ExecAllow lists. Enabled by default; only an explicit enabled: false runs without isolation.
type SandboxConfig struct {
	// Enabled turns on per-project workers and Landlock enforcement.
	// Defaults to true.
	Enabled *bool `yaml:"enabled,omitempty"`
	// ReadAllow lists additional absolute paths made readable to every sandboxed worker (e.g. a shared
	// read-only role repository or an extra /etc entry such as /etc/machine-id).
	ReadAllow []string `yaml:"read_allow,omitempty"`
	// WriteAllow lists additional absolute paths a sandboxed worker may
	// write to. Project directories stay read-only regardless of this list.
	WriteAllow []string `yaml:"write_allow,omitempty"`
	// ExecAllow lists absolute paths a sandboxed worker may execute; by default only the binaries the local Ansible machinery
	// needs itself. Add the commands playbooks run on localhost here, plus interpreters of scripts they invoke (e.g. /usr/bin/perl).
	ExecAllow []string `yaml:"exec_allow,omitempty"`
}

// IsEnabled reports whether sandboxing is on. It defaults to true: only an
// explicit enabled: false in server.yml turns it off.
func (s SandboxConfig) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// AuthConfig configures API authentication from the auth section of
// server.yml.
type AuthConfig struct {
	// Local configures local (database-backed) user login.
	Local LocalAuthConfig `yaml:"local,omitempty"`
	// Roles maps identities (users and directory groups) to permission roles. Optional: when absent every
	// authenticated identity is an admin, the behaviour before roles existed.
	Roles RolesConfig `yaml:"roles,omitempty"`
	// LDAP configures LDAP-backed login. Login is off unless Enabled is
	// true; then URL and BaseDN are required.
	LDAP LDAPServerConfig `yaml:"ldap,omitempty"`
	// OAuth2 configures OAuth2/OIDC-backed login. Login is off unless Enabled is true; then the client
	// credentials and provider endpoints are required.
	OAuth2 OAuth2ServerConfig `yaml:"oauth2,omitempty"`
}

// LocalAuthConfig is the auth.local block: local, database-backed user login — accounts created
// with `strangsible-server user add` (see also userCmd).
type LocalAuthConfig struct {
	// Enabled turns local user login on: when true, accounts created with `strangsible-server user add`
	// may log in; when false (default) local login is off even if accounts exist.
	Enabled bool `yaml:"enabled,omitempty"`
}

// RolesConfig maps identities to permission roles; global resolution takes the highest of the default role and the roles of the
// identity's directory groups. Per-project mappings live in project.yml (see ProjectSpec.Roles); local accounts have no groups.
type RolesConfig struct {
	// Default is the role every authenticated identity gets unless a Groups
	// entry grants a higher one. Defaults to "viewer".
	Default string `yaml:"default,omitempty"`
	// Groups maps directory (LDAP/OAuth2) group names to roles.
	Groups map[string]string `yaml:"groups,omitempty"`
}

// Enabled reports whether role settings are configured.
func (r RolesConfig) Enabled() bool {
	return r.Default != "" || len(r.Groups) > 0
}

// LDAPServerConfig is the auth.ldap block of server.yml: an LDAP directory
// to authenticate users against, with optional group resolution.
type LDAPServerConfig struct {
	// Enabled turns LDAP login on. When true, URL and BaseDN are required and validated at startup;
	// when false (default) the block is ignored and LDAP login is off.
	Enabled bool `yaml:"enabled,omitempty"`
	// URL of the LDAP server, e.g. ldap://127.0.0.1:389 or
	// ldaps://127.0.0.1:636. Required when Enabled.
	URL string `yaml:"url,omitempty"`
	// BaseDN is the search base for user lookups.
	BaseDN string `yaml:"base_dn,omitempty"`
	// UserFilter is the search filter for the user entry; %s is replaced
	// with the escaped username. Defaults to "(uid=%s)".
	UserFilter string `yaml:"user_filter,omitempty"`
	// BindDN and BindPassword are an optional service account used for the
	// user search; empty performs an anonymous search.
	BindDN       string `yaml:"bind_dn,omitempty"`
	BindPassword string `yaml:"bind_password,omitempty"`
	// GroupBaseDN is the search base for group entries. Empty disables
	// group (and therefore group-based role) resolution.
	GroupBaseDN string `yaml:"group_base_dn,omitempty"`
	// GroupUserAttr is the group attribute that holds member DNs.
	// Defaults to "member".
	GroupUserAttr string `yaml:"group_user_attr,omitempty"`
	// SkipTLSVerify disables TLS certificate verification.
	SkipTLSVerify bool `yaml:"skip_tls_verify,omitempty"`
	// CAFile is the path to a PEM file with CA certificate(s) trusted for the provider's TLS connection.
	// Optional; when empty the system root CAs are used.
	CAFile string `yaml:"ca_file,omitempty"`
}

// OAuth2ServerConfig is the auth.oauth2 block of server.yml: an
// OAuth2/OIDC provider (e.g. Keycloak) to log in through.
type OAuth2ServerConfig struct {
	// Enabled turns OAuth2 login on. When true, client credentials and provider endpoints are required and
	// validated at startup; when false (default) the block is ignored and OAuth2 login is off.
	Enabled bool `yaml:"enabled,omitempty"`
	// ClientID and ClientSecret are the registered OAuth2 client
	// credentials. Required when Enabled.
	ClientID     string `yaml:"client_id,omitempty"`
	ClientSecret string `yaml:"client_secret,omitempty"`
	// AuthURL, TokenURL and UserInfoURL are the provider endpoints.
	AuthURL     string `yaml:"auth_url,omitempty"`
	TokenURL    string `yaml:"token_url,omitempty"`
	UserInfoURL string `yaml:"user_info_url,omitempty"`
	// Scopes requested at authorization. Defaults to
	// ["openid", "profile", "email"].
	Scopes []string `yaml:"scopes,omitempty"`
	// RedirectURL is where the provider sends the user back with the authorization code; it must point at
	// this server's /api/v1/login/oauth2/callback.
	RedirectURL string `yaml:"redirect_url,omitempty"`
	// UsernameClaim is the userinfo claim that carries the username.
	// Defaults to "preferred_username".
	UsernameClaim string `yaml:"username_claim,omitempty"`
	// GroupsClaim is the userinfo claim carrying group names (list of strings or a single string). Empty
	// disables group (and therefore group-based role) resolution.
	GroupsClaim string `yaml:"groups_claim,omitempty"`
	// SkipTLSVerify disables TLS certificate verification.
	SkipTLSVerify bool `yaml:"skip_tls_verify,omitempty"`
	// CAFile is the path to a PEM file with CA certificate(s) trusted for the provider's TLS connection.
	// Optional; when empty the system root CAs are used.
	CAFile string `yaml:"ca_file,omitempty"`
}

// ToAuthConfig converts the config block to the auth package's LDAP config.
func (l *LDAPServerConfig) ToAuthConfig() auth.LDAPConfig {
	return auth.LDAPConfig{
		URL:           l.URL,
		BaseDN:        l.BaseDN,
		UserFilter:    l.UserFilter,
		BindDN:        l.BindDN,
		BindPassword:  l.BindPassword,
		GroupBaseDN:   l.GroupBaseDN,
		GroupUserAttr: l.GroupUserAttr,
		SkipTLSVerify: l.SkipTLSVerify,
		CAFile:        l.CAFile,
	}
}

// ToAuthConfig converts the config block to the auth package's OAuth2 config.
func (o *OAuth2ServerConfig) ToAuthConfig() auth.OAuth2Config {
	return auth.OAuth2Config{
		ClientID:      o.ClientID,
		ClientSecret:  o.ClientSecret,
		AuthURL:       o.AuthURL,
		TokenURL:      o.TokenURL,
		UserInfoURL:   o.UserInfoURL,
		Scopes:        o.Scopes,
		RedirectURL:   o.RedirectURL,
		UsernameClaim: o.UsernameClaim,
		GroupsClaim:   o.GroupsClaim,
		SkipTLSVerify: o.SkipTLSVerify,
		CAFile:        o.CAFile,
	}
}

// EncryptionConfig is the top-level encryption block: the symmetric key with which secret values and
// SSH private keys are encrypted at rest in the database.
type EncryptionConfig struct {
	// Key is the base64-encoded AES key of 16, 24 or 32 bytes. It is required: secret values and SSH
	// private keys are always encrypted at rest, and the server refuses to start without it.
	Key string `yaml:"key"`
}

// DatabaseConfig configures the database that stores run history.
type DatabaseConfig struct {
	// DSN is the required connection string: run history, users and the job queue share one database. A postgres:// (or postgresql://) URI selects PostgreSQL;
	// any other value (file path, file: or sqlite:// URI) is SQLite. River is PostgreSQL-only, so a full server needs postgres://; SQLite is for local dev/tests.
	DSN string `yaml:"dsn"`
}

// readYAML reads and unmarshals the YAML file at path into v.
func readYAML(path string, v any) error {
	//nolint:gosec // G304: path is an operator-specified configuration file
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %q: %w", path, err)
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %q: %w", path, err)
	}
	return nil
}

// readServer is the read/parse step of the server loaders. It does not
// validate: LoadServer validates server settings.
func readServer(path string) (ServerConfig, error) {
	var cfg ServerConfig
	if err := readYAML(path, &cfg); err != nil {
		return ServerConfig{}, err
	}
	return cfg, nil
}

// LoadServer reads only server.yml, without a project: for commands that need server-level settings
// (like the DSN) without resolving the full project inventory.
func LoadServer(serverPath string) (ServerConfig, error) {
	cfg, err := readServer(serverPath)
	if err != nil {
		return ServerConfig{}, err
	}
	if err := cfg.validate(); err != nil {
		return ServerConfig{}, err
	}
	return cfg, nil
}

// parseSchedule validates a robfig/cron v3 expression, rejecting schedules
// that never fire.
func parseSchedule(raw string) error {
	parsed, err := cron.ParseStandard(raw)
	if err != nil {
		return fmt.Errorf("invalid schedule %q: %w", raw, err)
	}
	if parsed.Next(time.Now()).IsZero() {
		return fmt.Errorf("schedule %q has no upcoming occurrence", raw)
	}
	return nil
}

// validate checks the server configuration and applies defaults.
func (s *ServerConfig) validate() error {
	if s.ListenAddr == "" {
		s.ListenAddr = ":8080"
	}
	if err := validateLogLevel("server", "log_level", &s.LogLevel, "info"); err != nil {
		return err
	}
	if err := validateLogLevel("server", "river_logs.level", &s.RiverLogs.Level, "warn"); err != nil {
		return err
	}
	if err := validateLogLevel("server", "database_logs.level", &s.DatabaseLogs.Level, "warn"); err != nil {
		return err
	}
	if strings.TrimSpace(s.Schedule) == "" {
		s.Schedule = "@every 15m"
	}
	if err := parseSchedule(s.Schedule); err != nil {
		return fmt.Errorf("server: schedule: %w", err)
	}
	if s.ScheduleJitter == nil {
		jitter := 5 * time.Minute
		s.ScheduleJitter = &jitter
	} else if *s.ScheduleJitter < 0 {
		return errors.New("server: schedule_jitter must not be negative")
	}
	if strings.TrimSpace(s.ProblemDocsURL) == "" {
		s.ProblemDocsURL = "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md"
	}
	if u, err := url.Parse(s.ProblemDocsURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("server: problem_docs_url %q must be an http(s) URL", s.ProblemDocsURL)
	}
	if strings.TrimSpace(s.Database.DSN) == "" {
		return errors.New("server: database.dsn is required")
	}
	if s.Workers <= 0 {
		s.Workers = 1
	}
	if err := validateRetention("server", &s.Retention); err != nil {
		return err
	}
	applyRetentionDefaults(&s.Retention)
	if err := validateHostCleanup("server", &s.HostCleanup); err != nil {
		return err
	}
	applyHostCleanupDefaults(&s.HostCleanup)
	if s.TLS.Enabled && (s.TLS.CertFile == "" || s.TLS.KeyFile == "") {
		return errors.New("server: tls.cert_file and tls.key_file are required when tls.enabled is set")
	}
	if err := s.validateAuth(); err != nil {
		return err
	}
	if err := s.validateEncryption(); err != nil {
		return err
	}
	return nil
}

// validateAuth checks the auth block (role map and explicitly enabled backends); each part is independent and optional, but an
// enabled but incomplete backend fails here. The at-least-one-backend requirement (unless auth_disable) is enforced at startup.
func (s *ServerConfig) validateAuth() error {
	a := &s.Auth
	if a.Roles.Enabled() {
		if _, err := auth.NewRoleSettings(a.Roles.Default, a.Roles.Groups, nil); err != nil {
			return fmt.Errorf("server: auth.roles: %w", err)
		}
	}
	if a.LDAP.Enabled {
		if _, err := auth.NewLDAPClient(a.LDAP.ToAuthConfig()); err != nil {
			return fmt.Errorf("server: auth.ldap: %w", err)
		}
	}
	if a.OAuth2.Enabled {
		if _, err := auth.NewOAuth2Client(a.OAuth2.ToAuthConfig()); err != nil {
			return fmt.Errorf("server: auth.oauth2: %w", err)
		}
	}
	return nil
}

// validateEncryption checks the top-level encryption block: the key is required (secrets and SSH keys are always encrypted
// at rest), must be base64 and decode to a 16, 24 or 32 byte AES key.
func (s *ServerConfig) validateEncryption() error {
	if strings.TrimSpace(s.Encryption.Key) == "" {
		return errors.New("server: encryption.key is required (base64-encoded AES key of 16, 24 or 32 bytes; generate one with `openssl rand -base64 32`)")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s.Encryption.Key))
	if err != nil {
		return fmt.Errorf("server: encryption.key is not valid base64: %w", err)
	}
	switch len(key) {
	case 16, 24, 32:
	default:
		return fmt.Errorf("server: encryption.key must decode to 16, 24 or 32 bytes (got %d)", len(key))
	}
	return nil
}

// validateLogLevel applies the default and checks the level accepted by utils/logging; "warning" is
// an alias for "warn" and is normalized to it.
func validateLogLevel(where, field string, level *string, def string) error {
	if *level == "" {
		*level = def
	}
	switch *level {
	case "debug", "info", "warn", "error":
	case "warning":
		*level = "warn"
	default:
		return fmt.Errorf("%s: %s must be one of debug, info, warn, error (got %q)", where, field, *level)
	}
	return nil
}

// validateRetention checks a retention block: a negative interval is
// invalid, while negative limits are the never-clean sentinel and accepted.
func validateRetention(where string, r *RetentionConfig) error {
	if r.Interval < 0 {
		return fmt.Errorf("%s: retention.interval must not be negative", where)
	}
	return nil
}

// applyRetentionDefaults fills a configured server retention block: unset limits become 180d / 10000, interval 1h; never-clean
// (negative) limits are kept. A block without any field stays off. Per-project blocks get no defaults; they override verbatim.
func applyRetentionDefaults(r *RetentionConfig) {
	if r.Interval == 0 && r.MaxAge == 0 && r.MaxCount == 0 {
		return
	}
	if r.MaxAge == 0 {
		r.MaxAge = 180 * 24 * time.Hour
	}
	if r.MaxCount == 0 {
		r.MaxCount = 10000
	}
	if r.Interval == 0 {
		r.Interval = time.Hour
	}
}

// validateHostCleanup checks a host cleanup block: a negative interval is
// invalid, while a negative delay is the never-clean sentinel and accepted.
func validateHostCleanup(where string, h *HostCleanupConfig) error {
	if h.Interval < 0 {
		return fmt.Errorf("%s: host_cleanup.interval must not be negative", where)
	}
	return nil
}

// applyHostCleanupDefaults fills a configured server host cleanup block: unset delay becomes 30d, interval 1h; a never-clean
// (negative) delay is kept. A block without any field stays off. Per-project blocks get no defaults; they override verbatim.
func applyHostCleanupDefaults(h *HostCleanupConfig) {
	if h.Interval == 0 && h.Delay == 0 {
		return
	}
	if h.Delay == 0 {
		h.Delay = 30 * 24 * time.Hour
	}
	if h.Interval == 0 {
		h.Interval = time.Hour
	}
}
