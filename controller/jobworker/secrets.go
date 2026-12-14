package jobworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/redact"
	"github.com/kakwa/strangsible/utils/vault"
)

// secretVariable is the name under which a run's declared secrets are injected
// into the playbook, as a single dict keyed by secret name. A playbook reads
// one as {{ strangsible_secrets.<name> }}.
const secretVariable = "strangsible_secrets" //nolint:gosec // G101: this is the name of the playbook variable, not a credential

// SecretProvider resolves one secret of a project to its value. Only the
// secret names cross the master/worker wire; the worker looks the values up at
// run time, so secret material never travels between processes. The project
// comes from the dispatch, so one provider serves every project a worker runs
// (a pinned worker always resolves its own project). A result wrapping
// store.ErrNotFound means the secret is not stored for the project.
type SecretProvider interface {
	Secret(ctx context.Context, project, name string) (string, error)
}

// NewStoredSecretProvider returns a SecretProvider that reads the project's
// secrets from the store on every call, so secrets added or rotated through
// the API take effect on the next run without a restart. The project row is
// resolved lazily per call, like the stored SSH-key provider: the master's
// startup sync can finish after an early-starting worker has opened its store.
// The vault client, when non-nil, resolves vault-type secrets from the
// configured Vault KV v2 mount at the secret's path; with a nil client a
// vault-type secret is a resolution error, not a silent omission.
func NewStoredSecretProvider(st store.Store, v *vault.Client) SecretProvider {
	return &storedSecretProvider{store: st, vault: v}
}

type storedSecretProvider struct {
	store store.Store
	vault *vault.Client
}

func (p *storedSecretProvider) Secret(ctx context.Context, project, name string) (string, error) {
	id, err := p.store.ProjectID(ctx, project)
	if err != nil {
		return "", err
	}
	secret, err := p.store.Secret(ctx, id, name)
	if err != nil {
		return "", err
	}
	if secret.Type != store.SecretTypeVault {
		return secret.Value, nil
	}
	if p.vault == nil {
		return "", fmt.Errorf("secret %q is stored in vault but the worker has no vault client configured", name)
	}
	data, err := p.vault.ReadKV(ctx, secret.Path)
	if err != nil {
		return "", fmt.Errorf("resolve secret %q: %w", name, err)
	}
	// The KV secret at the path holds one key per secret name, the same
	// shape the project export used.
	value, ok := data[name]
	if !ok {
		return "", fmt.Errorf("vault secret %q: no key %q at path %q", name, name, secret.Path)
	}
	return value, nil
}

// injectSecrets resolves the run's declared secrets, writes them to a private
// file and returns the extra-vars argument that points Ansible at it, an
// anonymizer for the run's output and a cleanup that removes the file. The
// anonymizer masks every current value and every value in the secrets' old
// value histories, so a rotated secret keeps being masked after rotation. A
// declared secret that is not stored for the project is an error: the run must
// not proceed with a hole in the variables the playbook expects.
func (s *Server) injectSecrets(req RunArgs) (args []string, anon *redact.Anonymizer, cleanup func(), err error) {
	cleanup = func() {}
	if len(req.Secrets) == 0 {
		return req.Args, redact.New(), cleanup, nil
	}
	if s.secrets == nil {
		return nil, nil, cleanup, fmt.Errorf("secrets are declared but the worker has no store to resolve them")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	values, missing, err := resolveSecrets(ctx, s.secrets, req.Project, req.Secrets)
	if err != nil {
		return nil, nil, cleanup, err
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, nil, cleanup, fmt.Errorf("secret(s) not found for project %q: %s", req.Project, strings.Join(missing, ", "))
	}

	// Build the strangsible_secrets dict and write it to a private file (0600).
	// The file holds plaintext secret material for the duration of the run
	// only; cleanup removes it when the run ends.
	secrets := make(map[string]any, len(values))
	raws := make([]string, 0, len(values))
	for name, raw := range values {
		secrets[name] = parseSecretValue(raw)
		raws = append(raws, raw)
	}
	payload, err := json.Marshal(map[string]any{secretVariable: secrets})
	if err != nil {
		return nil, nil, cleanup, fmt.Errorf("encode secrets: %w", err)
	}
	f, err := os.CreateTemp(s.scratch, secretVariable+"-*.json")
	if err != nil {
		return nil, nil, cleanup, fmt.Errorf("create secrets file: %w", err)
	}
	if _, werr := f.Write(payload); werr != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, nil, cleanup, fmt.Errorf("write secrets file: %w", werr)
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(f.Name())
		return nil, nil, cleanup, fmt.Errorf("close secrets file: %w", cerr)
	}
	cleanup = func() { _ = os.Remove(f.Name()) }

	raws = append(raws, s.oldValues(ctx, req.Project, values)...)
	injected := append(append([]string{}, req.Args...), "--extra-vars", "@"+f.Name())
	return injected, redact.New(scrubValues(raws)...), cleanup, nil
}

// oldValues returns the stored old-value histories of the resolved secrets. A
// companion is optional (a secret that was never rotated has none, and a
// vault-type secret never has one), so a missing companion is not an error.
// Each companion holds a JSON array of previous values; scrubValues expands it
// into the individual values to mask, so a rotated value keeps being masked
// although it is no longer current.
func (s *Server) oldValues(ctx context.Context, project string, values map[string]string) []string {
	var old []string
	for name := range values {
		value, err := s.secrets.Secret(ctx, project, store.OldValuesName(name))
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				s.logger.Warnw("event", "secret.old_values_failed", "secret", name, "error", err)
				continue
			}
			continue
		}
		old = append(old, value)
	}
	return old
}

// resolveSecrets looks up every declared secret by name. It returns the
// resolved values keyed by name and the names that are not stored; a missing
// name is a run failure, not a silent omission. Any other resolution error
// (a vault read failure, a secret stored in vault without a configured client)
// fails the run immediately.
func resolveSecrets(ctx context.Context, p SecretProvider, project string, names []string) (map[string]string, []string, error) {
	values := make(map[string]string, len(names))
	var missing []string
	seen := map[string]struct{}{}
	for _, name := range names {
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		value, err := p.Secret(ctx, project, name)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				missing = append(missing, name)
				continue
			}
			return nil, nil, fmt.Errorf("resolve secret %q for project %q: %w", name, project, err)
		}
		values[name] = value
	}
	return values, missing, nil
}

// parseSecretValue turns a stored secret value into the variable the playbook
// sees. A value that parses as a JSON object or array becomes a structured
// variable; any other value (a scalar, or a parse failure) is exposed as the
// raw string the playbook can decode with from_json.
func parseSecretValue(raw string) any {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	switch v.(type) {
	case map[string]any, []any:
		return v
	default:
		return raw
	}
}

// scrubValues derives the set of strings to redact from a run's output. Each
// secret's raw value is redacted whole, and — because Ansible may re-serialize
// a structured secret with different spacing or key order — every string leaf
// inside a structured value is redacted as well.
func scrubValues(raws []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(raws))
	add := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, raw := range raws {
		add(raw)
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err == nil {
			collectStringLeaves(v, add)
		}
	}
	return out
}

// collectStringLeaves appends every string reachable inside a parsed JSON value.
func collectStringLeaves(v any, add func(string)) {
	switch t := v.(type) {
	case string:
		add(t)
	case map[string]any:
		for _, val := range t {
			collectStringLeaves(val, add)
		}
	case []any:
		for _, val := range t {
			collectStringLeaves(val, add)
		}
	}
}

// redact masks every known secret out of s. It is a no-op when the redactor
// holds no secrets, so runs without secrets skip the work.
func redactString(a *redact.Anonymizer, s string) string {
	if !a.HasSecrets() {
		return s
	}
	return a.Anonymize(s)
}

// redactResult masks secret material out of the displayable parts of a run
// result in place: the display tail, play-level error messages, per-task
// diffs and errors, and any fact that echoes a secret. The masked result is
// what crosses the wire and is persisted, so secret values never reach the
// store.
func redactResult(result *ansible_playbook_wrapper.Result, a *redact.Anonymizer) {
	if !a.HasSecrets() {
		return
	}
	result.DisplayTail = a.Anonymize(result.DisplayTail)
	for i := range result.Errors {
		result.Errors[i].Message = a.Anonymize(result.Errors[i].Message)
	}
	for i := range result.Tasks {
		result.Tasks[i].Diff = a.Anonymize(result.Tasks[i].Diff)
		result.Tasks[i].Error = a.Anonymize(result.Tasks[i].Error)
	}
	for k, raw := range result.Facts {
		result.Facts[k] = json.RawMessage(a.Anonymize(string(raw)))
	}
}
