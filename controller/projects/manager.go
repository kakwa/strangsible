// Package projects manages strangsible's projects: git-backed ones stay
// cloned and pinned to a tracked ref, reloaded from .strangsible.yml on sync.
package projects

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/projects/git"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Sentinel errors returned by Sync so callers (the API) can classify them.
var (
	// ErrUnknownTarget is returned for a sync of a name that is not in the
	// project.
	ErrUnknownTarget = errors.New("unknown project")
	// ErrNotGit is returned for a sync of a project that has no git upstream.
	ErrNotGit = errors.New("project has no git upstream")
)

// secretResolveTimeout bounds the store lookups one project load performs to resolve its secrets.
const secretResolveTimeout = 10 * time.Second

// SecretsStore is the store view the manager renders {{ .Secrets.<name> }} from: a project's stored secrets, values decrypted.
type SecretsStore interface {
	// ProjectID resolves a project name to its row ID, or store.ErrNotFound.
	ProjectID(ctx context.Context, name string) (uint64, error)
	// ListSecrets returns a project's secrets in name order, values decrypted.
	ListSecrets(ctx context.Context, projectID uint64) ([]store.SecretRecord, error)
}

// syncTimeStore is optionally implemented by the store passed to New to
// persist per-project last_sync_at timestamps across restarts and workers.
type syncTimeStore interface {
	SetProjectLastSync(ctx context.Context, name string, ts time.Time) error
	ProjectLastSync(ctx context.Context, name string) (time.Time, bool, error)
}

// Manager owns the resolved project configs and the git checkouts of the
// projects that have an upstream repository.
type Manager struct {
	mu       sync.RWMutex
	projects map[string]cfg.ProjectConfig
	repos    map[string]*git.Repo
	refs     map[string]string    // effective tracked ref per git project
	lastSync map[string]time.Time // time of the last successful checkout sync
	locks    map[string]*sync.Mutex
	secrets  SecretsStore
	logger   *zap.SugaredLogger
}

// New builds a Manager from the resolved projects. keys is the store for SSH
// client keys/host keys (nil for workers); secrets resolves stored secret values.
func New(projects []cfg.ProjectConfig, logger *zap.Logger, keys git.KeyStore, secrets SecretsStore) *Manager {
	m := &Manager{
		projects: map[string]cfg.ProjectConfig{},
		repos:    map[string]*git.Repo{},
		refs:     map[string]string{},
		lastSync: map[string]time.Time{},
		locks:    map[string]*sync.Mutex{},
		secrets:  secrets,
		logger:   logging.Sugar(logger),
	}
	for _, t := range projects {
		m.projects[t.Name] = t
		m.locks[t.Name] = &sync.Mutex{}
		if t.Git.IsSet() {
			ref := t.Git.EffectiveRef()
			m.refs[t.Name] = ref
			repo := git.New(t.Git.URL, ref, t.Path, t.Git.Token, logger)
			// SSH auth is attached for every git project: ssh:// submodule URLs of
			// an https superproject then use the project's stored keys, not the agent.
			repo.SetSSHAuth(git.NewSSHAuth(t.Name, t.Git, keys))
			repo.SetSubmodulesSync(t.Git.SubmodulesSync)
			m.repos[t.Name] = repo
		}
	}
	return m
}

// HasGit reports whether any project has an upstream repository.
func (m *Manager) HasGit() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.repos) > 0
}

// Projects returns the resolved project configs, sorted by name.
func (m *Manager) Projects() []cfg.ProjectConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]cfg.ProjectConfig, 0, len(m.projects))
	for _, t := range m.projects {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Project returns the resolved config of one project.
func (m *Manager) Project(name string) (cfg.ProjectConfig, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.projects[name]
	return t, ok
}

// LastSync reports when a project's checkout was last synced from its git
// upstream. ok is false when the project is not git-backed or has never
// synced. When backed by a database store, the persisted timestamp is read so
// auto-syncs from workers and previous server runs are reflected.
func (m *Manager) LastSync(name string) (time.Time, bool) {
	if st, ok := m.secrets.(syncTimeStore); ok {
		ctx, cancel := context.WithTimeout(context.Background(), secretResolveTimeout)
		ts, found, err := st.ProjectLastSync(ctx, name)
		cancel()
		if err == nil && found {
			return ts, true
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	ts, ok := m.lastSync[name]
	return ts, ok
}

// gitNames returns the names of the git-backed projects, sorted.
func (m *Manager) gitNames() []string {
	names := make([]string, 0, len(m.repos))
	for name := range m.repos {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Sync moves the checkout to its tracked ref (or to branch, which becomes the
// new tracked ref) and reloads .strangsible.yml with template variables.
func (m *Manager) Sync(ctx context.Context, name, branch string) (string, bool, error) {
	m.mu.RLock()
	repo, ok := m.repos[name]
	_, known := m.projects[name]
	m.mu.RUnlock()
	if !ok {
		if known {
			return "", false, fmt.Errorf("%w: %q", ErrNotGit, name)
		}
		return "", false, fmt.Errorf("%w: %q", ErrUnknownTarget, name)
	}

	lock := m.locks[name]
	lock.Lock()
	defer lock.Unlock()

	if branch != "" {
		m.mu.Lock()
		m.refs[name] = branch
		m.mu.Unlock()
		repo.SetRef(branch)
	}

	rev, changed, err := repo.Sync(ctx)
	if err != nil {
		return "", false, err
	}
	now := time.Now().UTC()
	m.mu.Lock()
	m.lastSync[name] = now
	m.mu.Unlock()
	if st, ok := m.secrets.(syncTimeStore); ok {
		if err := st.SetProjectLastSync(ctx, name, now); err != nil {
			m.logger.Warnw("persist project last_sync_at failed", "project", name, "error", err)
		}
	}

	// Reload .strangsible.yml from the fresh checkout. A broken file does not roll
	// back: the old playbook list is kept, so a bad push cannot empty the project.
	t, err := m.loadTarget(ctx, name, m.refOf(name))
	if err != nil {
		m.logger.Warnw("reload .strangsible.yml after sync failed", "project", name, "error", err)
		return rev, changed, err
	}
	m.mu.Lock()
	m.projects[name] = t
	m.mu.Unlock()
	return rev, changed, nil
}

func (m *Manager) refOf(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.refs[name]
}

// Reload re-reads .strangsible.yml of every git-backed project without touching
// git; workers share the checkouts. Projects failing to load keep their previous list.
func (m *Manager) Reload() error {
	var firstErr error
	for _, name := range m.gitNames() {
		lock := m.locks[name]
		lock.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), secretResolveTimeout)
		t, err := m.loadTarget(ctx, name, m.refOf(name))
		cancel()
		lock.Unlock()
		if err != nil {
			m.logger.Warnw("reload .strangsible.yml failed", "project", name, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		m.mu.Lock()
		m.projects[name] = t
		m.mu.Unlock()
	}
	return firstErr
}

// loadTarget reads the project's .strangsible.yml, applying templating ({{ .Branch }}, {{ .Secrets.<name> }} and the project's vars).
func (m *Manager) loadTarget(ctx context.Context, name, ref string) (cfg.ProjectConfig, error) {
	m.mu.RLock()
	previous := m.projects[name]
	m.mu.RUnlock()
	secrets, err := m.resolveSecrets(ctx, name)
	if err != nil {
		return cfg.ProjectConfig{}, fmt.Errorf("project %q: resolve secrets: %w", name, err)
	}
	spec := cfg.ProjectSpec{
		Name:        previous.Name,
		Path:        previous.Path,
		Git:         previous.Git,
		Retention:   previous.Retention,
		HostCleanup: previous.HostCleanup,
		Vars:        previous.Vars,
		SSH: cfg.ProjectSSHConfig{
			StaticKeys: previous.SSHKeys,
			UserCAs:    previous.UserCAs,
			HostCAs:    previous.HostCAs,
		},
	}
	return cfg.LoadProject(spec, previous.Path, map[string]string{
		"Name":   previous.Name,
		"Branch": ref,
	}, secrets)
}

// resolveSecrets maps the project's stored secrets to their current values; no store or missing project row renders without secrets.
func (m *Manager) resolveSecrets(ctx context.Context, name string) (map[string]string, error) {
	if m.secrets == nil {
		return nil, nil
	}
	id, err := m.secrets.ProjectID(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	records, err := m.secrets.ListSecrets(ctx, id)
	if err != nil {
		return nil, err
	}
	secrets := make(map[string]string, len(records))
	for _, rec := range records {
		if len(rec.Values) > 0 {
			secrets[rec.Name] = rec.Values[len(rec.Values)-1]
		} else {
			secrets[rec.Name] = ""
		}
	}
	return secrets, nil
}
