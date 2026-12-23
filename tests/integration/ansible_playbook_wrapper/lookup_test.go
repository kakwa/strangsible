package ansible_playbook_wrapper_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
)

// Tests for the strangsible_secret lookup plugin.
//
// The embedded interpreter allows exactly one lifecycle per process: it
// snapshots os.environ during Py_InitializeEx (so the STRANGSIBLE_* variables
// cannot change between runs) and cryptography cannot be re-imported after
// Py_Finalize (so a second Runner crashes). Every scenario below therefore
// re-execs this test binary as a subprocess carrying its own environment, and
// the worker mode at the bottom runs one playbook and records its structured
// result as JSON for the parent to assert on.

const (
	workerPlaybookEnv = "STRANGSIBLE_TEST_PLAYBOOK"
	workerResultEnv   = "STRANGSIBLE_TEST_RESULT"
	workerWorkDirEnv  = "STRANGSIBLE_TEST_WORKDIR"
	workerExtraVarEnv = "STRANGSIBLE_TEST_EXTRA_VAR"

	// ansibleMissingMark is printed by the worker when ansible is not
	// installed, so the parent skips instead of failing.
	ansibleMissingMark = "STRANGSIBLE_ANSIBLE_MISSING"
)

// TestLookupWorker runs one playbook in a fresh interpreter carrying the
// environment its parent set, and records the structured result as JSON. It
// is inert unless a scenario below invokes it.
func TestLookupWorker(t *testing.T) {
	playbook := os.Getenv(workerPlaybookEnv)
	resultPath := os.Getenv(workerResultEnv)
	if playbook == "" || resultPath == "" {
		t.Skip("lookup worker mode: not invoked by a scenario")
	}

	runner, err := ansible_playbook_wrapper.NewRunner(nil, t.TempDir())
	if err != nil {
		t.Fatalf("NewRunner() error: %v", err)
	}
	defer runner.Close()

	args := []string{"-i", "localhost,", "-e", "ansible_connection=local"}
	if extra := os.Getenv(workerExtraVarEnv); extra != "" {
		args = append(args, "-e", extra)
	}
	args = append(args, playbook)

	result, err := runner.RunDir(os.Getenv(workerWorkDirEnv), args...)
	if err != nil {
		if strings.Contains(err.Error(), "No module named 'ansible'") {
			fmt.Println(ansibleMissingMark)
			return
		}
		t.Fatalf("Run() error: %v", err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if err := os.WriteFile(resultPath, data, 0o600); err != nil {
		t.Fatalf("write result: %v", err)
	}
}

// lookupScenario runs one playbook in a fresh directory in a subprocess
// carrying env; see lookupScenarioIn for the directory-owning variant.
func lookupScenario(t *testing.T, env map[string]string, playbook string, extraVar ...string) (ansible_playbook_wrapper.Result, string) {
	t.Helper()
	return lookupScenarioIn(t, t.TempDir(), env, playbook, extraVar...)
}

// lookupScenarioIn runs one playbook in dir in a subprocess carrying env, and
// returns the structured result the worker recorded along with dir (the
// worker's working directory, so scenarios can inspect files the run created).
// Inherited STRANGSIBLE_* variables and PYTHONPATH are dropped so each
// scenario fully owns its configuration.
func lookupScenarioIn(t *testing.T, dir string, env map[string]string, playbook string, extraVar ...string) (ansible_playbook_wrapper.Result, string) {
	t.Helper()

	playbookPath := writePlaybook(t, dir, "lookup.yml", playbook)
	resultPath := filepath.Join(dir, "result.json")

	cmdEnv := make([]string, 0, len(os.Environ())+len(env)+6)
	for _, entry := range os.Environ() {
		key := entry
		if i := strings.IndexByte(entry, '='); i >= 0 {
			key = entry[:i]
		}
		if strings.HasPrefix(key, "STRANGSIBLE_") || key == "PYTHONPATH" {
			continue
		}
		cmdEnv = append(cmdEnv, entry)
	}
	cmdEnv = append(cmdEnv,
		workerPlaybookEnv+"="+playbookPath,
		workerResultEnv+"="+resultPath,
		workerWorkDirEnv+"="+dir,
	)
	for _, extra := range extraVar {
		if extra != "" {
			cmdEnv = append(cmdEnv, workerExtraVarEnv+"="+extra)
		}
	}
	for k, v := range env {
		cmdEnv = append(cmdEnv, k+"="+v)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLookupWorker$", "-test.timeout=3m")
	cmd.Env = cmdEnv
	out, err := cmd.CombinedOutput()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		t.Fatalf("worker timed out after 4m:\n%s", out)
	case strings.Contains(string(out), ansibleMissingMark):
		t.Skip("ansible is not installed in the embedded Python environment")
	case err != nil:
		t.Fatalf("worker failed: %v\n%s", err, out)
	}

	data, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read worker result: %v\nworker output:\n%s", err, out)
	}
	var result ansible_playbook_wrapper.Result
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode worker result: %v\nworker output:\n%s", err, out)
	}
	return result, dir
}

// resultMessages flattens everything the run recorded into one string so
// failure assertions can search it.
func resultMessages(r ansible_playbook_wrapper.Result) string {
	var sb strings.Builder
	for _, task := range r.Tasks {
		sb.WriteString(task.Task)
		sb.WriteString("\n")
		sb.WriteString(task.Error)
		sb.WriteString("\n")
	}
	for _, e := range r.Errors {
		sb.WriteString(e.Message)
		sb.WriteString("\n")
	}
	sb.WriteString(r.DisplayTail)
	return sb.String()
}

func startSecretsServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(t *testing.T, w http.ResponseWriter, code int, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

// createModule writes a Python module exposing generate(name) and returns its
// directory, for PYTHONPATH, so the worker's interpreter can import it.
func createModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := "def generate(name):\n    return \"generated-\" + name\n"
	if err := os.WriteFile(filepath.Join(dir, "secretgen.py"), []byte(src), 0o600); err != nil {
		t.Fatalf("write create module: %v", err)
	}
	return dir
}

func TestLookupLocalURLDefault(t *testing.T) {
	// Neither STRANGSIBLE_URL nor STRANGSIBLE_LOCAL is set, so the plugin
	// falls back to STRANGSIBLE_LOCAL_URL — the loopback URL the worker
	// derives from server.yml's listen address. Access control still
	// applies: the bearer token's owner needs the secret-manager role.
	var mu sync.Mutex
	var authSeen string
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/proj/secrets/db_password" {
			mu.Lock()
			authSeen = r.Header.Get("Authorization")
			mu.Unlock()
			writeJSON(t, w, http.StatusOK, map[string]any{
				"name":   "db_password",
				"values": []string{"old-value", "current-value"},
			})
			return
		}
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_LOCAL_URL": srv.URL,
		"STRANGSIBLE_TOKEN":     "test-token",
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the current (last) value
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'db_password', project='proj') == 'current-value'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
	mu.Lock()
	defer mu.Unlock()
	if authSeen != "Bearer test-token" {
		t.Errorf("Authorization = %q, want %q", authSeen, "Bearer test-token")
	}
}

func TestLookupExternalCreate(t *testing.T) {
	// STRANGSIBLE_URL points the plugin at a remote server (the dev-laptop
	// case); a missing secret is created with the create function and POSTed.
	var mu sync.Mutex
	var posted map[string]any
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/proj/secrets" {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode POST body: %v", err)
			}
			mu.Lock()
			posted = body
			mu.Unlock()
			writeJSON(t, w, http.StatusCreated, body)
			return
		}
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	modDir := createModule(t)
	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_URL":   srv.URL,
		"STRANGSIBLE_TOKEN": "test-token",
		"PYTHONPATH":        modDir,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the created value
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'api_key', project='proj', create='secretgen:generate') == 'generated-api_key'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
	mu.Lock()
	defer mu.Unlock()
	if posted["name"] != "api_key" {
		t.Errorf("POST name = %v, want api_key", posted["name"])
	}
	values, _ := posted["values"].([]any)
	if len(values) != 1 || values[0] != "generated-api_key" {
		t.Errorf("POST values = %v, want [generated-api_key]", posted["values"])
	}
}

func TestLookupProjectSecretgenDir(t *testing.T) {
	// The create module sits in the project's own plugins/secretgen directory
	// next to the playbook, with no PYTHONPATH. This is the worker layout:
	// the loaded plugin is the embedded copy (installed in the worker's
	// runtime directory, where no project files exist), so the project's
	// create module is only reachable relative to the playbook directory.
	var mu sync.Mutex
	var posted map[string]any
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/proj/secrets" {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode POST body: %v", err)
			}
			mu.Lock()
			posted = body
			mu.Unlock()
			writeJSON(t, w, http.StatusCreated, body)
			return
		}
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	dir := t.TempDir()
	genDir := filepath.Join(dir, "plugins", "secretgen")
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatalf("create secretgen dir: %v", err)
	}
	src := "def generate(name):\n    return \"generated-\" + name\n"
	if err := os.WriteFile(filepath.Join(genDir, "secretgen.py"), []byte(src), 0o600); err != nil {
		t.Fatalf("write create module: %v", err)
	}

	result, _ := lookupScenarioIn(t, dir, map[string]string{
		"STRANGSIBLE_URL":   srv.URL,
		"STRANGSIBLE_TOKEN": "test-token",
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the project secretgen module was used
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'adminpw', project='proj', create='secretgen:generate') == 'generated-adminpw'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
	mu.Lock()
	defer mu.Unlock()
	if posted["name"] != "adminpw" {
		t.Errorf("POST name = %v, want adminpw", posted["name"])
	}
}

func TestLookupConflict(t *testing.T) {
	// The first GET 404s, the create POST hits a 409 (a concurrent run
	// stored its own value first), and the re-GET returns the stored value,
	// which wins over the locally generated one.
	var mu sync.Mutex
	gets := 0
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/proj/secrets/contested":
			gets++
			if gets == 1 {
				writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
				return
			}
			writeJSON(t, w, http.StatusOK, map[string]any{
				"name":   "contested",
				"values": []string{"stored-value"},
			})
		case r.Method == http.MethodPost:
			writeJSON(t, w, http.StatusConflict, map[string]any{"error": "already exists"})
		default:
			writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
		}
	})

	modDir := createModule(t)
	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_URL": srv.URL,
		"PYTHONPATH":      modDir,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the stored value wins
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'contested', project='proj', create='secretgen:generate') == 'stored-value'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
}

func TestLookupMissing(t *testing.T) {
	// Without a create function a missing secret is an error, not an empty
	// string; a typo'd secret name must not silently pass.
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_URL": srv.URL,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Read a missing secret
      ansible.builtin.debug:
        msg: "{{ lookup('strangsible_secret', 'gone', project='proj') }}"
`)
	if result.ExitCode == 0 {
		t.Fatalf("ExitCode = 0, want a failure; messages:\n%s", resultMessages(result))
	}
	if !strings.Contains(resultMessages(result), "not found") {
		t.Errorf("messages do not mention the missing secret:\n%s", resultMessages(result))
	}
}

func TestLookupCreateFromEnv(t *testing.T) {
	// STRANGSIBLE_CREATE supplies the create function when the lookup does
	// not pass one.
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writeJSON(t, w, http.StatusCreated, map[string]any{"name": "env_key", "values": []string{"generated-env_key"}})
			return
		}
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	modDir := createModule(t)
	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_URL":    srv.URL,
		"STRANGSIBLE_CREATE": "secretgen:generate",
		"PYTHONPATH":         modDir,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the env create function was used
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'env_key', project='proj') == 'generated-env_key'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
}

func TestLookupFileRead(t *testing.T) {
	// STRANGSIBLE_LOCAL switches to the YAML file backend; the path comes
	// from the file option. Plain and list entries both resolve to their
	// last value, and several terms render comma-joined unless wantlist.
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets.yml")
	content := "db_password: current-value\nmulti:\n  - v1\n  - v2\nsecond: other-value\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatalf("write secrets file: %v", err)
	}

	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_LOCAL": "true",
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert plain, list and multi-term lookups
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'db_password', project='proj', file='`+file+`') == 'current-value'
          - lookup('strangsible_secret', 'multi', 'db_password', project='proj', file='`+file+`', wantlist=true) == ['v2', 'current-value']
          - lookup('strangsible_secret', 'db_password', 'second', project='proj', file='`+file+`') == 'current-value,other-value'
          - lookup('strangsible_secret', 'multi', project='proj', file='`+file+`', wantlist=true) == ['v2']
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
}

func TestLookupFileCreate(t *testing.T) {
	// A missing secret in file mode is created and persisted to the file
	// named by STRANGSIBLE_LOCAL_FILE, with 0600 permissions. The dotted
	// module.function form of create is accepted too.
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets.yml") // does not exist yet

	modDir := createModule(t)
	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_LOCAL":      "true",
		"STRANGSIBLE_LOCAL_FILE": file,
		"PYTHONPATH":             modDir,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the created value
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'token', project='proj', create='secretgen.generate') == 'generated-token'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read created file: %v", err)
	}
	if !strings.Contains(string(data), "generated-token") {
		t.Errorf("file content = %q, want it to contain generated-token", data)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat created file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want 600", perm)
	}
}

func TestLookupFileDefaultPath(t *testing.T) {
	// With no file option and no STRANGSIBLE_LOCAL_FILE, the file backend
	// uses strangsible-secrets.yml in the playbook's working directory.
	modDir := createModule(t)
	result, dir := lookupScenario(t, map[string]string{
		"STRANGSIBLE_LOCAL": "true",
		"PYTHONPATH":        modDir,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the created value
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'default_key', project='proj', create='secretgen:generate') == 'generated-default_key'
`)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
	data, err := os.ReadFile(filepath.Join(dir, "strangsible-secrets.yml"))
	if err != nil {
		t.Fatalf("read default secrets file: %v", err)
	}
	if !strings.Contains(string(data), "generated-default_key") {
		t.Errorf("file content = %q, want it to contain generated-default_key", data)
	}
}

func TestLookupProjectFromExtraVar(t *testing.T) {
	// The worker injects the project as the strangsible_project extra var,
	// so playbooks need not repeat it on every lookup.
	srv := startSecretsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/projects/from-var/secrets/x" {
			writeJSON(t, w, http.StatusOK, map[string]any{"name": "x", "values": []string{"via-extra-var"}})
			return
		}
		writeJSON(t, w, http.StatusNotFound, map[string]any{"error": "not found"})
	})

	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_URL": srv.URL,
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Assert the extra-var project was used
      ansible.builtin.assert:
        that:
          - lookup('strangsible_secret', 'x') == 'via-extra-var'
`, "strangsible_project=from-var")
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0; messages:\n%s", result.ExitCode, resultMessages(result))
	}
}

func TestLookupNoProject(t *testing.T) {
	// Without a project option or extra var the lookup cannot resolve a
	// secret and must fail loudly.
	result, _ := lookupScenario(t, map[string]string{
		"STRANGSIBLE_LOCAL": "true", // file mode: the failure happens before any IO
	}, `
- hosts: all
  gather_facts: false
  tasks:
    - name: Read without a project
      ansible.builtin.debug:
        msg: "{{ lookup('strangsible_secret', 'x') }}"
`)
	if result.ExitCode == 0 {
		t.Fatalf("ExitCode = 0, want a failure; messages:\n%s", resultMessages(result))
	}
	if !strings.Contains(resultMessages(result), "no project") {
		t.Errorf("messages do not mention the missing project:\n%s", resultMessages(result))
	}
}
