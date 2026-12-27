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
	ListenAddr     string            `yaml:"listen_addr,omitempty"`
	LogLevel       string            `yaml:"log_level,omitempty"`
	RiverLogs      LogsConfig        `yaml:"river_logs,omitempty"`
	DatabaseLogs   LogsConfig        `yaml:"database_logs,omitempty"`
	Schedule       string            `yaml:"schedule,omitempty"`
	ScheduleJitter *time.Duration    `yaml:"schedule_jitter,omitempty"`
	Database       DatabaseConfig    `yaml:"database,omitempty"`
	Workers        int               `yaml:"workers,omitempty"`
	Workdir        string            `yaml:"workdir,omitempty"`
	ProblemDocsURL string            `yaml:"problem_docs_url,omitempty"`
	AuthDisable    bool              `yaml:"auth_disable,omitempty"`
	Auth           AuthConfig        `yaml:"auth,omitempty"`
	Encryption     EncryptionConfig  `yaml:"encryption,omitempty"`
	Sandbox        SandboxConfig     `yaml:"sandbox,omitempty"`
	Retention      RetentionConfig   `yaml:"retention,omitempty"`
	HostCleanup    HostCleanupConfig `yaml:"host_cleanup,omitempty"`
	TLS            TLSConfig         `yaml:"tls,omitempty"`
}

// WorkdirPath resolves Workdir to an absolute path.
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

// LogsConfig is a logging block of server.yml.
type LogsConfig struct {
	Level string `yaml:"level,omitempty"`
}

// TLSConfig enables HTTPS for the HTTP server.
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled,omitempty"`
	CertFile string `yaml:"cert_file,omitempty"`
	KeyFile  string `yaml:"key_file,omitempty"`
}

// HostCleanupConfig controls automatic host removal.
type HostCleanupConfig struct {
	Interval time.Duration `yaml:"interval,omitempty"`
	Delay    time.Duration `yaml:"delay,omitempty"`
}

// Enabled reports whether automatic host cleanup is configured.
func (h HostCleanupConfig) Enabled() bool { return h.Delay > 0 }

// RetentionConfig purges finished run history.
type RetentionConfig struct {
	Interval time.Duration `yaml:"interval,omitempty"`
	MaxAge   time.Duration `yaml:"max_age,omitempty"`
	MaxCount int           `yaml:"max_count,omitempty"`
}

// Enabled reports whether either retention rule is configured.
func (r RetentionConfig) Enabled() bool {
	return r.MaxAge > 0 || r.MaxCount > 0
}

// SandboxConfig controls Landlock isolation between projects.
type SandboxConfig struct {
	Enabled    *bool    `yaml:"enabled,omitempty"`
	ReadAllow  []string `yaml:"read_allow,omitempty"`
	WriteAllow []string `yaml:"write_allow,omitempty"`
	ExecAllow  []string `yaml:"exec_allow,omitempty"`
}

// IsEnabled reports whether sandboxing is on.
func (s SandboxConfig) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// AuthConfig configures API authentication.
type AuthConfig struct {
	Local  LocalAuthConfig    `yaml:"local,omitempty"`
	Roles  RolesConfig        `yaml:"roles,omitempty"`
	LDAP   LDAPServerConfig   `yaml:"ldap,omitempty"`
	OAuth2 OAuth2ServerConfig `yaml:"oauth2,omitempty"`
}

// LocalAuthConfig is the auth.local block: local, database-backed user login.
type LocalAuthConfig struct {
	Enabled bool `yaml:"enabled,omitempty"`
}

// RolesConfig maps identities to permission roles.
type RolesConfig struct {
	Default string            `yaml:"default,omitempty"`
	Groups  map[string]string `yaml:"groups,omitempty"`
}

// Enabled reports whether role settings are configured.
func (r RolesConfig) Enabled() bool {
	return r.Default != "" || len(r.Groups) > 0
}

// LDAPServerConfig is the auth.ldap block of server.yml: an LDAP directory to authenticate users against.
type LDAPServerConfig struct {
	Enabled       bool   `yaml:"enabled,omitempty"`
	URL           string `yaml:"url,omitempty"`
	BaseDN        string `yaml:"base_dn,omitempty"`
	UserFilter    string `yaml:"user_filter,omitempty"`
	BindDN        string `yaml:"bind_dn,omitempty"`
	BindPassword  string `yaml:"bind_password,omitempty"`
	GroupBaseDN   string `yaml:"group_base_dn,omitempty"`
	GroupUserAttr string `yaml:"group_user_attr,omitempty"`
	SkipTLSVerify bool   `yaml:"skip_tls_verify,omitempty"`
	CAFile        string `yaml:"ca_file,omitempty"`
}

// OAuth2ServerConfig is the auth.oauth2 block of server.yml: an OAuth2/OIDC provider to log in through.
type OAuth2ServerConfig struct {
	Enabled       bool     `yaml:"enabled,omitempty"`
	ClientID      string   `yaml:"client_id,omitempty"`
	ClientSecret  string   `yaml:"client_secret,omitempty"`
	AuthURL       string   `yaml:"auth_url,omitempty"`
	TokenURL      string   `yaml:"token_url,omitempty"`
	UserInfoURL   string   `yaml:"user_info_url,omitempty"`
	Scopes        []string `yaml:"scopes,omitempty"`
	RedirectURL   string   `yaml:"redirect_url,omitempty"`
	UsernameClaim string   `yaml:"username_claim,omitempty"`
	GroupsClaim   string   `yaml:"groups_claim,omitempty"`
	SkipTLSVerify bool     `yaml:"skip_tls_verify,omitempty"`
	CAFile        string   `yaml:"ca_file,omitempty"`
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

// EncryptionConfig is the top-level encryption block.
type EncryptionConfig struct {
	Key string `yaml:"key"`
}

// DatabaseConfig configures the database that stores run history.
type DatabaseConfig struct {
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

// readServer reads and parses server.yml.
func readServer(path string) (ServerConfig, error) {
	var cfg ServerConfig
	if err := readYAML(path, &cfg); err != nil {
		return ServerConfig{}, err
	}
	return cfg, nil
}

// LoadServer reads and validates only server.yml.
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

// parseSchedule validates a robfig/cron v3 schedule expression.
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

// validateAuth checks the role map and each enabled login backend.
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

// validateEncryption checks that encryption.key is set and decodes to a 16, 24 or 32 byte AES key.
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

// validateLogLevel applies the default and checks the level.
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

// validateRetention checks a retention block.
func validateRetention(where string, r *RetentionConfig) error {
	if r.Interval < 0 {
		return fmt.Errorf("%s: retention.interval must not be negative", where)
	}
	return nil
}

// applyRetentionDefaults fills a configured server retention block with defaults.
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

// validateHostCleanup checks a host cleanup block.
func validateHostCleanup(where string, h *HostCleanupConfig) error {
	if h.Interval < 0 {
		return fmt.Errorf("%s: host_cleanup.interval must not be negative", where)
	}
	return nil
}

// applyHostCleanupDefaults fills a configured server host cleanup block with defaults.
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
