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

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/project_manager/git"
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

// Manager owns the resolved project configs and the git checkouts of the
// projects that have an upstream repository.
type Manager struct {
	mu       sync.RWMutex
	projects map[string]cfg.ProjectConfig
	repos    map[string]*git.Repo
	refs     map[string]string // effective tracked ref per git project
	logger   *zap.SugaredLogger
}

// New builds a Manager from the resolved projects. Git-backed projects get a
// checkout pinned to their configured ref (branch shorthand honored). keys is
// the database store SSH remotes read client keys and host key decisions
// from; managers that never sync git (workers) pass nil, and an SSH sync
// without a store fails with a clear error instead of falling back.
func New(projects []cfg.ProjectConfig, logger *zap.Logger, keys git.KeyStore) *Manager {
	m := &Manager{
		projects: map[string]cfg.ProjectConfig{},
		repos:    map[string]*git.Repo{},
		refs:     map[string]string{},
		logger:   logging.Sugar(logger),
	}
	for _, t := range projects {
		m.projects[t.Name] = t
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
	defer m.mu.RUnlock()
	repo, ok := m.repos[name]
	if !ok {
		return GitStatus{}, false
	}
	st := GitStatus{URL: repo.URL(), Ref: m.refs[name], Cloned: repo.IsCloned()}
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
	m.mu.Lock()
	defer m.mu.Unlock()

	repo, ok := m.repos[name]
	if !ok {
		if _, known := m.projects[name]; known {
			return "", false, fmt.Errorf("%w: %q", ErrNotGit, name)
		}
		return "", false, fmt.Errorf("%w: %q", ErrUnknownTarget, name)
	}
	if branch != "" {
		m.refs[name] = branch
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
	t, err := m.loadTargetLocked(name, m.refs[name])
	if err != nil {
		m.logger.Errorw("reload .strangsible.yml after sync failed", "project", name, "error", err)
		return rev, changed, err
	}
	m.projects[name] = t
	return rev, changed, nil
}

// Reload re-reads the .strangsible.yml of every git-backed project from its
// checkout without touching git. Worker processes, which share the master's
// checkouts, use it to resolve the playbooks their SSH managers are built
// from. A project whose file fails to load keeps its previous (possibly
// empty) playbook list; the first error is returned.
func (m *Manager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var firstErr error
	for _, name := range m.gitNames() {
		t, err := m.loadTargetLocked(name, m.refs[name])
		if err != nil {
			m.logger.Errorw("reload .strangsible.yml failed", "project", name, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		m.projects[name] = t
	}
	return firstErr
}

// loadTargetLocked reads the project's .strangsible.yml from its checkout
// directory, applying templating ({{ .Branch }} plus the project's vars).
// The caller must hold m.mu.
func (m *Manager) loadTargetLocked(name, ref string) (cfg.ProjectConfig, error) {
	previous := m.projects[name]
	spec := cfg.ProjectSpec{
		Name:            previous.Name,
		Path:            previous.Path,
		Git:             previous.Git,
		Retention:       previous.Retention,
		HostCleanup:     previous.HostCleanup,
		Vars:            previous.Vars,
		SSHKeys:         previous.SSHKeys,
		SSHCertificates: previous.SSHCertificates,
		SSHHostKeys:     previous.SSHHostKeys,
	}
	return cfg.LoadProject(spec, previous.Path, map[string]string{
		"Name":   previous.Name,
		"Branch": ref,
	})
}
