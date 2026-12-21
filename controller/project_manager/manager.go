// Package project_manager manages strangsible's projects and their projects. Git-backed projects
// are kept cloned into their configured path and pinned to a tracked ref
// (branch, tag or commit); a sync moves the checkout and reloads the
// project's .strangsible.yml, so per-branch content (templated paths such as
// `inventory: inventories/{{ .Branch }}.ini`) takes effect immediately.
package project_manager

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/project_manager/git"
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

// Manager owns the resolved project configs and the git checkouts of the
// projects that have an upstream repository.
type Manager struct {
	mu       sync.RWMutex
	projects map[string]cfg.ProjectConfig
	repos    map[string]*git.Repo
	refs     map[string]string // effective tracked ref per git project
	locks    map[string]*sync.Mutex
	secrets  SecretsStore
	logger   *zap.SugaredLogger
}

// New builds a Manager from the resolved projects. Git-backed projects get a
// checkout pinned to their configured ref (branch shorthand honored). keys is
// the database store SSH remotes read client keys and host key decisions
// from; managers that never sync git (workers) pass nil, and an SSH sync
// without a store fails with a clear error instead of falling back. secrets resolves the stored secret values on every load; nil means any reference fails.
func New(projects []cfg.ProjectConfig, logger *zap.Logger, keys git.KeyStore, secrets SecretsStore) *Manager {
	m := &Manager{
		projects: map[string]cfg.ProjectConfig{},
		repos:    map[string]*git.Repo{},
		refs:     map[string]string{},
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
			// SSH auth is attached for every git project, not only SSH
			// remotes: ssh:// submodule URLs of an https superproject then
			// authenticate with the project's stored keys instead of
			// falling back to the SSH agent.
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

// GitStatus reports the checkout state of a git-backed project.
type GitStatus struct {
	URL    string `json:"url"`
	Ref    string `json:"ref"`
	Rev    string `json:"rev,omitempty"`
	Cloned bool   `json:"cloned"`
}

// GitStatus returns the checkout state of a git-backed project.
func (m *Manager) GitStatus(name string) (GitStatus, bool) {
	m.mu.RLock()
	repo, ok := m.repos[name]
	var st GitStatus
	if ok {
		st = GitStatus{URL: repo.URL(), Ref: m.refs[name]}
	}
	m.mu.RUnlock()
	if !ok {
		return GitStatus{}, false
	}
	st.Cloned = repo.IsCloned()
	if st.Cloned {
		_, rev, err := repo.Status(context.Background())
		if err == nil {
			st.Rev = rev
		}
	}
	return st, true
}

// InitialSync syncs every git-backed project to its tracked ref. A failure on
// one project does not stop the others; the first error is returned so the
// caller can report it. Projects whose .strangsible.yml fails to load keep their
// previous (possibly empty) playbook list.
func (m *Manager) InitialSync(ctx context.Context) error {
	var firstErr error
	for _, name := range m.gitNames() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, _, err := m.Sync(ctx, name, ""); err != nil {
			m.logger.Errorw("initial project sync failed", "project", name, "error", err)
			if firstErr == nil {
				firstErr = fmt.Errorf("project %q: %w", name, err)
			}
		}
	}
	return firstErr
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

// Sync moves the project's checkout to its tracked ref (or to branch when
// given, which becomes the new tracked ref) and reloads the project's
// .strangsible.yml, substituting the template variables (the current ref as
// {{ .Branch }} plus the project's vars). It returns the new HEAD revision
// and whether the revision changed.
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

	lock := m.syncLock(name)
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

	// Reload the project's .strangsible.yml from the fresh checkout. A broken
	// file does not roll the checkout back: the old playbook list is kept
	// and the error is reported, so a bad push is visible but cannot freeze
	// the project on an empty playbook list.
	t, err := m.loadTarget(ctx, name, m.refOf(name))
	if err != nil {
		m.logger.Errorw("reload .strangsible.yml after sync failed", "project", name, "error", err)
		return rev, changed, err
	}
	m.mu.Lock()
	m.projects[name] = t
	m.mu.Unlock()
	return rev, changed, nil
}

func (m *Manager) syncLock(name string) *sync.Mutex {
	m.mu.RLock()
	lock, ok := m.locks[name]
	m.mu.RUnlock()
	if ok {
		return lock
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if lock, ok = m.locks[name]; !ok {
		lock = &sync.Mutex{}
		m.locks[name] = lock
	}
	return lock
}

func (m *Manager) refOf(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.refs[name]
}

// Reload re-reads the .strangsible.yml of every git-backed project from its
// checkout without touching git. Worker processes, which share the master's
// checkouts, use it to resolve the playbooks their SSH managers are built
// from. A project whose file fails to load keeps its previous (possibly
// empty) playbook list; the first error is returned.
func (m *Manager) Reload() error {
	var firstErr error
	for _, name := range m.gitNames() {
		lock := m.syncLock(name)
		lock.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), secretResolveTimeout)
		t, err := m.loadTarget(ctx, name, m.refOf(name))
		cancel()
		lock.Unlock()
		if err != nil {
			m.logger.Errorw("reload .strangsible.yml failed", "project", name, "error", err)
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
