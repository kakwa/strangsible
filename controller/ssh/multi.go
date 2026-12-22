package ssh

import (
	"fmt"
	"reflect"
	"sync"
)

// Multi dispatches bridge requests to per-playbook managers; the runner marks
// the active scope with SetActive before each run, since requests carry no scope.
type Multi struct {
	mu       sync.Mutex
	managers map[string]*Manager
	active   string
}

// NewMulti builds a dispatcher over the given managers; the result is never
// nil, so SSH plugins and the bridge are installed either way.
func NewMulti(managers map[string]*Manager) *Multi {
	if managers == nil {
		managers = map[string]*Manager{}
	}
	return &Multi{managers: managers}
}

// Replace swaps in next's managers, keeping unchanged scopes' managers (pool
// and signers preserved); runs must be serialized by the caller.
func (m *Multi) Replace(next *Multi) {
	if m == nil || next == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	merged := make(map[string]*Manager, len(next.managers))
	for scope, newMgr := range next.managers {
		old, ok := m.managers[scope]
		if !ok {
			merged[scope] = newMgr
			continue
		}
		if reflect.DeepEqual(old.conf, newMgr.conf) {
			merged[scope] = old
			continue
		}
		old.Close()
		merged[scope] = newMgr
	}
	for scope, old := range m.managers {
		if _, ok := next.managers[scope]; !ok {
			old.Close()
		}
	}
	m.managers = merged
	if _, ok := merged[m.active]; !ok {
		m.active = ""
	}
}

// SetActive marks the scope whose manager serves the upcoming run's bridge
// requests; callers must serialize runs (they do, through the applier's mutex).
func (m *Multi) SetActive(scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.managers[scope]; !ok {
		return fmt.Errorf("ssh: no SSH manager for scope %q", scope)
	}
	m.active = scope
	return nil
}

// ClearActive drops the active scope. It is called before jobs that do not
// use the Go-managed transport so a stale manager cannot serve their requests.
func (m *Multi) ClearActive() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = ""
}

func (m *Multi) activeManager() (*Manager, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == "" {
		return nil, fmt.Errorf("ssh: no active scope (set one before running playbooks)")
	}
	mgr, ok := m.managers[m.active]
	if !ok || mgr == nil {
		return nil, fmt.Errorf("ssh: no SSH manager for active scope %q", m.active)
	}
	return mgr, nil
}

// Exec runs a command over a reused SSH connection of the active project.
func (m *Multi) Exec(ep Endpoint, command string, stdin []byte) (ExecResult, error) {
	mgr, err := m.activeManager()
	if err != nil {
		return ExecResult{}, err
	}
	return mgr.Exec(ep, command, stdin)
}

// Rsync performs a native rsync transfer on the active project. See
// Manager.Rsync for the argument semantics.
func (m *Multi) Rsync(ep Endpoint, args []string, localPath, remotePath string, sender bool, rsyncPath string) (RsyncResult, error) {
	mgr, err := m.activeManager()
	if err != nil {
		return RsyncResult{}, err
	}
	return mgr.Rsync(ep, args, localPath, remotePath, sender, rsyncPath)
}

// Put writes a local file to the remote host over SFTP on the active project.
func (m *Multi) Put(ep Endpoint, remotePath string, content []byte, mode uint32) error {
	mgr, err := m.activeManager()
	if err != nil {
		return err
	}
	return mgr.Put(ep, remotePath, content, mode)
}

// Fetch reads a remote file over SFTP on the active project.
func (m *Multi) Fetch(ep Endpoint, remotePath string) ([]byte, error) {
	mgr, err := m.activeManager()
	if err != nil {
		return nil, err
	}
	return mgr.Fetch(ep, remotePath)
}

// Close closes the pooled connections of every playbook scope.
func (m *Multi) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mgr := range m.managers {
		mgr.Close()
	}
}
