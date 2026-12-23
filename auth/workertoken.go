package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"sync"
)

// workerTokenPrefix marks machine-issued worker tokens. The database token
// store uses "st_" for user tokens; the distinct prefix keeps the two
// families apart.
const workerTokenPrefix = "stw_"

// WorkerTokenOwner is the account name machine-issued worker tokens resolve
// to. It is a label only: the token's power comes from its project scope, not
// from this account, which needs no database row.
const WorkerTokenOwner = "worker"

// WorkerToken is one machine-issued token handed to a project's worker at
// spawn time. Raw is the secret value: it exists only in the master's memory
// and in the worker's environment, and is never written to the database.
type WorkerToken struct {
	Raw     string
	Owner   string
	Project string
}

// WorkerTokens is the registry of machine tokens the master keeps for its
// workers. Tokens are generated in memory on first use and die with the
// server process: a restart mints fresh ones, which is safe because the
// master restarts its workers too. The database token store cannot serve
// this purpose because it keeps hashes only and could never hand a raw value
// back to a restarted worker.
type WorkerTokens struct {
	mu        sync.Mutex
	byProject map[string]WorkerToken
}

// NewWorkerTokens returns an empty registry.
func NewWorkerTokens() *WorkerTokens {
	return &WorkerTokens{byProject: map[string]WorkerToken{}}
}

// Token returns the token for project, generating and registering it on the
// first call. The job manager asks at spawn time, so a restarted worker
// reuses the same in-memory token.
func (w *WorkerTokens) Token(project string) (WorkerToken, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t, ok := w.byProject[project]; ok {
		return t, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return WorkerToken{}, fmt.Errorf("generate worker token: %w", err)
	}
	t := WorkerToken{
		Raw:     workerTokenPrefix + hex.EncodeToString(raw),
		Owner:   WorkerTokenOwner,
		Project: project,
	}
	w.byProject[project] = t
	return t, nil
}

// Lookup returns the token registered for a raw bearer value. The registry
// holds one token per project, so the scan is cheap; the comparison is
// constant-time so a wrong guess cannot be timed token by token.
func (w *WorkerTokens) Lookup(raw string) (WorkerToken, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range w.byProject {
		if subtle.ConstantTimeCompare([]byte(t.Raw), []byte(raw)) == 1 {
			return t, true
		}
	}
	return WorkerToken{}, false
}
