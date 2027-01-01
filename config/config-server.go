// Package config loads strangsible's runtime configuration from YAML files only (no environment
// variables): server.yml (process settings), project.yml (project inventory), .strangsible.yml (playbook jobs).
package cfg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultMaxForks is the default upper bound on Ansible --forks per playbook run.
	DefaultMaxForks = 25

	// DefaultJobTimeout is the default maximum duration for a single playbook run.
	DefaultJobTimeout = 30 * time.Minute
)

// ServerConfig is the content of server.yml.
type ServerConfig struct {
	ListenAddr     string            `yaml:"listen_addr,omitempty"`
	LogLevel       string            `yaml:"log_level,omitempty" validate:"oneof=debug info warn error"`
	RiverLogs      LogsConfig        `yaml:"river_logs,omitempty"`
	DatabaseLogs   LogsConfig        `yaml:"database_logs,omitempty"`
	Schedule       string            `yaml:"schedule,omitempty" validate:"cron"`
	ScheduleJitter *time.Duration    `yaml:"schedule_jitter,omitempty" validate:"omitempty,gte=0"`
	Database       DatabaseConfig    `yaml:"database,omitempty"`
	Workers        int               `yaml:"workers,omitempty"`
	MaxForks       int               `yaml:"max_forks,omitempty"`
	JobTimeout     time.Duration     `yaml:"job_timeout,omitempty"`
	Workdir        string            `yaml:"workdir,omitempty"`
	ProblemDocsURL string            `yaml:"problem_docs_url,omitempty" validate:"httpurl"`
	WebhookURL     string            `yaml:"webhook_url,omitempty" validate:"omitempty,httpurl"`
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
	return filepath.Clean(resolveAbsPath(filepath.Dir(serverPath), dir))
}

// LogsConfig is a logging block of server.yml.
type LogsConfig struct {
	Level string `yaml:"level,omitempty" validate:"oneof=debug info warn error"`
}

// TLSConfig enables HTTPS for the HTTP server.
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled,omitempty"`
	CertFile string `yaml:"cert_file,omitempty" validate:"required_if=Enabled true"`
	KeyFile  string `yaml:"key_file,omitempty" validate:"required_if=Enabled true"`
}

// HostCleanupConfig controls automatic host removal.
type HostCleanupConfig struct {
	Interval time.Duration `yaml:"interval,omitempty" validate:"gte=0"`
	Delay    time.Duration `yaml:"delay,omitempty"`
}

// Enabled reports whether automatic host cleanup is configured.
func (h HostCleanupConfig) Enabled() bool { return h.Delay > 0 }

// RetentionConfig purges finished run history.
type RetentionConfig struct {
	Interval time.Duration `yaml:"interval,omitempty" validate:"gte=0"`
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
	Enabled         bool `yaml:"enabled,omitempty"`
	auth.LDAPConfig `yaml:",inline"`
}

// OAuth2ServerConfig is the auth.oauth2 block of server.yml: an OAuth2/OIDC provider to log in through.
type OAuth2ServerConfig struct {
	Enabled           bool `yaml:"enabled,omitempty"`
	auth.OAuth2Config `yaml:",inline"`
}

// ToAuthConfig converts the config block to the auth package's LDAP config.
func (l *LDAPServerConfig) ToAuthConfig() auth.LDAPConfig { return l.LDAPConfig }

// ToAuthConfig converts the config block to the auth package's OAuth2 config.
func (o *OAuth2ServerConfig) ToAuthConfig() auth.OAuth2Config { return o.OAuth2Config }

// EncryptionConfig is the top-level encryption block.
type EncryptionConfig struct {
	Key string `yaml:"key" validate:"required,base64,aeskey"`
}

// DatabaseConfig configures the database that stores run history.
type DatabaseConfig struct {
	DSN string `yaml:"dsn" validate:"required"`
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
	normalizeLogLevel(&s.LogLevel, "info")
	normalizeLogLevel(&s.RiverLogs.Level, "warn")
	normalizeLogLevel(&s.DatabaseLogs.Level, "warn")
	if strings.TrimSpace(s.Schedule) == "" {
		s.Schedule = "@every 15m"
	}
	if s.ScheduleJitter == nil {
		jitter := 5 * time.Minute
		s.ScheduleJitter = &jitter
	}
	if strings.TrimSpace(s.ProblemDocsURL) == "" {
		s.ProblemDocsURL = "https://github.com/kakwa/strangsible/blob/main/docs/999-problems.md"
	}
	if raw := strings.TrimSpace(s.WebhookURL); raw != "" {
		s.WebhookURL = strings.TrimRight(raw, "/")
	}
	s.Database.DSN = strings.TrimSpace(s.Database.DSN)
	s.Encryption.Key = strings.TrimSpace(s.Encryption.Key)
	if s.Workers <= 0 {
		s.Workers = 1
	}
	if s.MaxForks < 0 {
		return fmt.Errorf("server: max_forks must be >= 1 (got %d)", s.MaxForks)
	}
	if s.MaxForks == 0 {
		s.MaxForks = DefaultMaxForks
	}
	if s.JobTimeout < 0 {
		return fmt.Errorf("server: job_timeout must be > 0 (got %s)", s.JobTimeout)
	}
	if s.JobTimeout == 0 {
		s.JobTimeout = DefaultJobTimeout
	}
	if err := validateStruct("server", s); err != nil {
		return err
	}
	applyRetentionDefaults(&s.Retention)
	applyHostCleanupDefaults(&s.HostCleanup)
	return s.validateAuth()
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

func normalizeLogLevel(level *string, def string) {
	if *level == "" {
		*level = def
	}
	if *level == "warning" {
		*level = "warn"
	}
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
