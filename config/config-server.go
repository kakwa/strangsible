// Package config loads strangsible's runtime configuration from three kinds of
// YAML files:
//
//   - server.yml: process-level settings (listen address, log level, default
//     run schedule, database, auth placeholder).
//   - project.yml: the inventory of Ansible projects (projects) that
//     strangsible applies; a project may carry a git upstream that strangsible
//     clones and keeps in sync.
//   - .strangsible.yml: one per project, at the root of the project directory.
//     Each entry of its `playbooks` list is a named job with its own
//     playbook file, inventory, cron schedule and Ansible/SSH options.
//
// Configuration is file-only: there are no environment variables.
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
	// RiverLogs holds the logging settings for the River job queue library.
	// It is independent of LogLevel so River's internal chatter can be
	// quietened without hiding strangsible's own logs. Defaults to warn.
	RiverLogs RiverLogsConfig `yaml:"river_logs,omitempty"`
	// DatabaseLogs holds the logging settings for the GORM SQL statements the
	// run-history store emits. It is independent of LogLevel so query chatter
	// can be quietened (or turned on at debug) without affecting strangsible's
	// own logs. Defaults to warn: errors and slow queries, nothing else.
	DatabaseLogs DatabaseLogsConfig `yaml:"database_logs,omitempty"`
	// Schedule is the fallback schedule for jobs that do not set one in
	// .strangsible.yml, in robfig/cron v3 format. Defaults to @every 15m.
	Schedule string `yaml:"schedule,omitempty"`
	// ScheduleJitter is the window over which runs sharing the same schedule
	// are spread: each job gets a stable offset within the window derived
	// from its name, so identically scheduled playbooks do not all fire at
	// the same instant. Set it to 0s to disable. Defaults to 5m.
	ScheduleJitter *time.Duration `yaml:"schedule_jitter,omitempty"`
	// Database configures the run-history database.
	Database DatabaseConfig `yaml:"database,omitempty"`
	// Workers is how many worker child processes the master spawns to
	// execute playbook jobs. Each worker owns one embedded Ansible
	// interpreter, so more workers allow more concurrent runs. Defaults to 1.
	Workers int `yaml:"workers,omitempty"`
	// Workdir is the base directory for strangsible's runtime files: the
	// worker socket tree, sandbox manifests, per-project scratch
	// directories and each worker's embedded Ansible plugins. An absolute
	// path is used as-is; a relative path resolves against the server
	// configuration file's directory. Defaults to "workdir" next to
	// server.yml.
	Workdir string `yaml:"workdir,omitempty"`
	// ProblemDocsURL is the base of the documentation that the API's
	// problem (RFC 9457) error documents point at: every error the API
	// answers with carries a type URL of the form
	// <problem_docs_url>#<anchor> that describes the condition, so a
	// client can de-reference the type of any error it receives. Defaults
	// to the strangsible repository's docs/999-problems.md.
	ProblemDocsURL string `yaml:"problem_docs_url,omitempty"`
	// AuthDisable forces UI authentication off, running the API open. Unless
	// it is set, at least one login backend (auth.local.enabled,
	// auth.ldap.enabled or auth.oauth2.enabled) must be enabled; without
	// one the server refuses to start. It is for local/dev setups where the
	// UI should stay open to anonymous visitors.
	AuthDisable bool `yaml:"auth_disable,omitempty"`
	// Auth configures API authentication: login backends and role mappings.
	Auth AuthConfig `yaml:"auth,omitempty"`
	// Encryption holds the symmetric key used to encrypt secret values and
	// SSH private keys at rest in the database. Optional: an absent block
	// stores them in clear, the legacy behaviour.
	Encryption EncryptionConfig `yaml:"encryption,omitempty"`
	// Sandbox configures Landlock isolation of playbook runs. Enabled by
	// default: it pins each worker to one project and denies Ansible writes
	// outside a per-worker scratch directory.
	Sandbox SandboxConfig `yaml:"sandbox,omitempty"`
	// Retention is the default run-history policy for projects that do
	// not declare their own. Disabled when both limits are zero.
	Retention RetentionConfig `yaml:"retention,omitempty"`
	// HostCleanup is the default policy for removing hosts that are no
	// longer in a project's inventory and have not been seen for a while.
	HostCleanup HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	// Vault configures the Vault (or OpenBao) KV v2 backend that holds the
	// values of vault-type secrets, which are read from it at run time.
	// Optional: an absent block (no addr) leaves vault-type secret values
	// reporting that Vault is not configured.
	Vault VaultConfig `yaml:"vault,omitempty"`
	// TLS configures HTTPS for the HTTP server. It is disabled unless
	// TLS.Enabled is set.
	TLS TLSConfig `yaml:"tls,omitempty"`
}

// WorkdirPath resolves Workdir to an absolute path: an absolute value is
// used as-is, a relative one against the server configuration file's
// directory. An empty value defaults to the "workdir" subdirectory of that
// directory, so strangsible's runtime files live next to its configuration by
// default.
func (s *ServerConfig) WorkdirPath(serverPath string) (string, error) {
	dir := strings.TrimSpace(s.Workdir)
	if dir == "" {
		dir = "workdir"
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(serverPath), dir)
	}
	return filepath.Clean(dir), nil
}

// RiverLogsConfig is the `river_logs` block of server.yml. It only applies to
// logs emitted by the River library (client and migrator); strangsible's own
// scheduler entries still follow server.log_level.
type RiverLogsConfig struct {
	// Level is debug, info, warn (also accepted: warning) or error.
	// Defaults to warn.
	Level string `yaml:"level,omitempty"`
}

// DatabaseLogsConfig is the `database_logs` block of server.yml. It only
// applies to the GORM SQL statements logged by the run-history store; the
// store's own lifecycle entries still follow server.log_level.
type DatabaseLogsConfig struct {
	// Level is debug, info, warn (also accepted: warning) or error. At warn
	// (the default) only errors and slow queries are logged; debug logs every
	// statement. Defaults to warn.
	Level string `yaml:"level,omitempty"`
}

// TLSConfig enables HTTPS for the HTTP server. When Enabled is true the
// server serves the API and UI over TLS using the certificate and key files,
// both of which are then required; when it is false the server serves plain
// HTTP on listen_addr and the file settings are ignored.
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

// HostCleanupConfig controls automatic host removal. Delay is the minimum
// age of the host's last sight before it may be removed; an unset server
// delay defaults to 30d and a negative Delay is the never-clean sentinel.
// Interval is the maintenance cadence and is only read from server.yml. The
// block is off when absent or entirely empty. Per-project blocks override
// the server policy verbatim, without the defaults.
type HostCleanupConfig struct {
	Interval time.Duration `yaml:"interval,omitempty"`
	Delay    time.Duration `yaml:"delay,omitempty"`
}

// Enabled reports whether automatic host cleanup is configured: a negative
// (never-clean) delay does not count.
func (h HostCleanupConfig) Enabled() bool { return h.Delay > 0 }

// VaultConfig is the optional `vault` block of server.yml: the Vault (or
// OpenBao) KV v2 backend that holds the values of vault-type secrets. It is
// server-level, like the certificate Vault spec of a playbook, but shared by
// every project: each vault-type secret points at one KV secret path (one
// key per secret name), and the value is read under the secret's own key.
// strangsible only reads from the store; the values are managed externally.
// An absent block (no addr) leaves vault-type secret reads reporting that
// Vault is not configured.
type VaultConfig struct {
	// Addr is the base URL of the Vault server, for example
	// http://vault:8200. Required when the block is present.
	Addr string `yaml:"addr,omitempty"`
	// Namespace selects a Vault namespace (Enterprise). Empty for a
	// single-tenant server.
	Namespace string `yaml:"namespace,omitempty"`
	// KV is the name of the KV v2 secrets engine mount that stores the
	// vault-type secret values. Defaults to "secret".
	KV string `yaml:"kv,omitempty"`
	// AuthMount is the AppRole auth mount used to log in. Defaults to
	// "approle".
	AuthMount string `yaml:"auth_mount,omitempty"`
	// RoleID is the AppRole role ID, inline or from RoleIDFile.
	RoleID string `yaml:"role_id,omitempty"`
	// RoleIDFile points at a file holding the AppRole role ID.
	RoleIDFile string `yaml:"role_id_file,omitempty"`
	// SecretID is the AppRole secret ID, inline or from SecretIDFile.
	SecretID string `yaml:"secret_id,omitempty"`
	// SecretIDFile points at a file holding the AppRole secret ID.
	SecretIDFile string `yaml:"secret_id_file,omitempty"`
	// CACertFile is a PEM file of CA certificates used to verify the Vault
	// server. Empty accepts the system roots.
	CACertFile string `yaml:"ca_cert_file,omitempty"`
}

// Enabled reports whether a vault block is configured.
func (v VaultConfig) Enabled() bool { return v.Addr != "" }

// RetentionConfig purges finished run history. MaxAge removes runs older
// than the duration; MaxCount keeps only the newest N runs. Unset server
// limits default to 180d / 10000 and a negative limit is the never-clean
// sentinel. Both limits can be combined: a run is purged when either rule
// selects it. Interval is the maintenance cadence and is only read from
// server.yml. The block is off when absent or entirely empty. Per-project
// blocks override the server policy verbatim, without the defaults.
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

// SandboxConfig controls Landlock isolation between projects. A sandboxed
// worker can only read its own project, a limited set of system paths
// (/usr plus a default /etc set) and the paths listed below; execution is
// denied except for an allow list. It is enabled by default: only an
// explicit enabled: false runs without isolation.
type SandboxConfig struct {
	// Enabled turns on per-project workers and Landlock enforcement.
	// Defaults to true.
	Enabled *bool `yaml:"enabled,omitempty"`
	// ReadAllow lists additional absolute paths made readable to every
	// sandboxed worker (for example a shared, read-only role repository or
	// an extra /etc entry such as /etc/machine-id).
	ReadAllow []string `yaml:"read_allow,omitempty"`
	// WriteAllow lists additional absolute paths a sandboxed worker may
	// write to. Project directories stay read-only regardless of this list.
	WriteAllow []string `yaml:"write_allow,omitempty"`
	// ExecAllow lists absolute paths a sandboxed worker may execute. By
	// default only the binaries the local Ansible machinery needs itself
	// are allowed (the sh wrapper, env, the linker, network setup tools
	// and the local python3 interpreters). Add the commands playbooks run
	// on localhost here; the interpreters of scripts they invoke need
	// entries too (e.g. /usr/bin/perl for pvesh).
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
	// Roles maps identities (users and directory groups) to permission
	// roles. Optional: when the block is absent every authenticated
	// identity is an admin, the behaviour before roles existed.
	Roles RolesConfig `yaml:"roles,omitempty"`
	// LDAP configures LDAP-backed login. Login is off unless Enabled is
	// true; then URL and BaseDN are required.
	LDAP LDAPServerConfig `yaml:"ldap,omitempty"`
	// OAuth2 configures OAuth2/OIDC-backed login (e.g. Keycloak). Login is
	// off unless Enabled is true; then the client credentials and provider
	// endpoints are required.
	OAuth2 OAuth2ServerConfig `yaml:"oauth2,omitempty"`
}

// LocalAuthConfig is the auth.local block of server.yml: local,
// database-backed user login — the accounts created with
// `strangsible-server user add`.
type LocalAuthConfig struct {
	// Enabled turns local user login on. When true, accounts created with
	// `strangsible-server user add` may log in through POST /login; when false
	// (the default) local login is off even if accounts exist.
	Enabled bool `yaml:"enabled,omitempty"`
}

// RolesConfig maps identities to permission roles. Global resolution takes
// the highest of the default role and the roles configured for each of the
// identity's directory groups. Per-project group mappings live in the
// projects' own project.yml entries (see ProjectSpec.Roles). Local accounts
// have no groups; their roles are stored with the account
// (`strangsible-server user add --role`).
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
	// Enabled turns LDAP login on. When true, URL and BaseDN are required
	// and validated at startup; when false (the default) the block is
	// ignored and LDAP login is off.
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
	// CAFile is the path to a PEM file with the CA certificate(s) trusted
	// for an ldaps:// connection. Optional; only used for TLS. When empty
	// the system root CAs are used.
	CAFile string `yaml:"ca_file,omitempty"`
}

// OAuth2ServerConfig is the auth.oauth2 block of server.yml: an
// OAuth2/OIDC provider (e.g. Keycloak) to log in through.
type OAuth2ServerConfig struct {
	// Enabled turns OAuth2 login on. When true, the client credentials and
	// the provider endpoints are required and validated at startup; when
	// false (the default) the block is ignored and OAuth2 login is off.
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
	// RedirectURL is where the provider sends the user back with the
	// authorization code; it must point at this server's
	// /api/v1/login/oauth2/callback.
	RedirectURL string `yaml:"redirect_url,omitempty"`
	// UsernameClaim is the userinfo claim that carries the username.
	// Defaults to "preferred_username".
	UsernameClaim string `yaml:"username_claim,omitempty"`
	// GroupsClaim is the userinfo claim that carries group names; it may
	// hold a list of strings or a single string. Empty disables group
	// (and therefore group-based role) resolution.
	GroupsClaim string `yaml:"groups_claim,omitempty"`
	// SkipTLSVerify disables TLS certificate verification.
	SkipTLSVerify bool `yaml:"skip_tls_verify,omitempty"`
	// CAFile is the path to a PEM file with the CA certificate(s) trusted
	// for the provider's TLS connection. Optional; only used for TLS. When
	// empty the system root CAs are used.
	CAFile string `yaml:"ca_file,omitempty"`
}

// EncryptionConfig is the top-level encryption block of server.yml. It
// holds the symmetric key with which secret values and SSH private keys
// are encrypted at rest in the database.
type EncryptionConfig struct {
	// Key is the base64-encoded AES key of 16, 24 or 32 bytes. It is
	// required: secret values and SSH private keys are always encrypted
	// at rest, and the server refuses to start without it.
	Key string `yaml:"key"`
}

// DatabaseConfig configures the database that stores run history.
type DatabaseConfig struct {
	// DSN is the connection string. It is required: run history, users and
	// the job queue all live in the same database.
	//
	// PostgreSQL is selected by a postgres:// (or postgresql://) URI. Any
	// other value is treated as SQLite: a file path, a file: URI, or a
	// sqlite:// URI. Note the scheduler's River job queue is PostgreSQL-only,
	// so a full server still needs a postgres:// DSN; SQLite is intended for
	// local development and tests of the store itself.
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

// LoadServer reads only the server.yml file, without a project. It is
// used by commands that need server-level settings (like the DSN) without
// resolving the full project inventory.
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
	if err := s.validateVault(); err != nil {
		return err
	}
	if err := s.validateAuth(); err != nil {
		return err
	}
	if err := s.validateEncryption(); err != nil {
		return err
	}
	return nil
}

// validateVault checks the optional vault block and applies its defaults. An
// absent block (no addr) is valid and leaves Vault disabled.
func (s *ServerConfig) validateVault() error {
	v := &s.Vault
	if !v.Enabled() {
		return nil
	}
	u, err := url.Parse(v.Addr)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("server: vault.addr %q must be an http(s) URL", v.Addr)
	}
	if (v.RoleID == "" && v.RoleIDFile == "") || (v.SecretID == "" && v.SecretIDFile == "") {
		return errors.New("server: vault requires role_id/secret_id or role_id_file/secret_id_file")
	}
	if v.KV == "" {
		v.KV = "secret"
	}
	if v.AuthMount == "" {
		v.AuthMount = "approle"
	}
	return nil
}

// validateAuth checks the auth block: the role map and the explicitly
// enabled login backends. Each part is independent and optional; a backend
// that is enabled but incomplete fails here, and the requirement that at
// least one backend is enabled (unless auth_disable is set) is enforced by
// the server at startup.
func (s *ServerConfig) validateAuth() error {
	a := &s.Auth
	if a.Roles.Enabled() {
		if _, err := auth.NewRoleSettings(a.Roles.Default, a.Roles.Groups, nil); err != nil {
			return fmt.Errorf("server: auth.roles: %w", err)
		}
	}
	if a.LDAP.Enabled {
		if _, err := auth.NewLDAPClient(auth.LDAPConfig{
			URL:           a.LDAP.URL,
			BaseDN:        a.LDAP.BaseDN,
			UserFilter:    a.LDAP.UserFilter,
			BindDN:        a.LDAP.BindDN,
			BindPassword:  a.LDAP.BindPassword,
			GroupBaseDN:   a.LDAP.GroupBaseDN,
			GroupUserAttr: a.LDAP.GroupUserAttr,
			SkipTLSVerify: a.LDAP.SkipTLSVerify,
			CAFile:        a.LDAP.CAFile,
		}); err != nil {
			return fmt.Errorf("server: auth.ldap: %w", err)
		}
	}
	if a.OAuth2.Enabled {
		if _, err := auth.NewOAuth2Client(auth.OAuth2Config{
			ClientID:      a.OAuth2.ClientID,
			ClientSecret:  a.OAuth2.ClientSecret,
			AuthURL:       a.OAuth2.AuthURL,
			TokenURL:      a.OAuth2.TokenURL,
			UserInfoURL:   a.OAuth2.UserInfoURL,
			Scopes:        a.OAuth2.Scopes,
			RedirectURL:   a.OAuth2.RedirectURL,
			UsernameClaim: a.OAuth2.UsernameClaim,
			GroupsClaim:   a.OAuth2.GroupsClaim,
			SkipTLSVerify: a.OAuth2.SkipTLSVerify,
			CAFile:        a.OAuth2.CAFile,
		}); err != nil {
			return fmt.Errorf("server: auth.oauth2: %w", err)
		}
	}
	return nil
}

// validateEncryption checks the top-level encryption block. The key is
// required: secret values and SSH private keys are always encrypted at
// rest. It must be base64 and decode to 16, 24 or 32 bytes of AES key
// material.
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

// validateLogLevel applies the default and checks the level against the
// values accepted by utils/logging. "warning" is accepted as an alias for
// "warn" and normalized to it.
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

// applyRetentionDefaults fills in the defaults of a configured server
// retention block: unset limits become 180d / 10000 and the interval 1h.
// Never-clean (negative) limits are kept. A block without any field stays
// off: retention is only active once the block is set. Per-project blocks
// do not get the defaults; they override the server policy verbatim.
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

// applyHostCleanupDefaults fills in the defaults of a configured server host
// cleanup block: an unset delay becomes 30d and the interval 1h. A
// never-clean (negative) delay is kept. A block without any field stays off:
// cleanup is only active once the block is set. Per-project blocks do not
// get the defaults; they override the server policy verbatim.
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
