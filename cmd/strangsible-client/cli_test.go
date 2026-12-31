package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoginBrowserCallback(t *testing.T) {
	origOpen := openBrowserFn
	defer func() { openBrowserFn = origOpen }()

	openBrowserFn = func(targetURL string) error {
		go func() {
			u, err := url.Parse(targetURL)
			if err != nil {
				return
			}
			q := u.Query()
			cb, err := url.Parse(q.Get("callback"))
			if err != nil {
				return
			}
			cbQ := cb.Query()
			cbQ.Set("token", "ust_testtoken123")
			cbQ.Set("state", q.Get("state"))
			cbQ.Set("name", q.Get("name"))
			cbQ.Set("expires_at", "2026-12-31T23:59:59Z")
			cb.RawQuery = cbQ.Encode()
			resp, err := http.Get(cb.String()) //nolint:gosec,noctx // test loopback callback
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	t.Setenv(envURL, "https://strangsible.example.com")

	var stdout, stderr bytes.Buffer
	cmd := newRootCmd()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"login", "--timeout", "5s"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("login failed: %v", err)
	}
	got := stdout.String()
	if !strings.Contains(got, "export STRANGSIBLE_URL='https://strangsible.example.com'") {
		t.Fatalf("missing STRANGSIBLE_URL export in %q", got)
	}
	if !strings.Contains(got, "export STRANGSIBLE_TOKEN='ust_testtoken123'") {
		t.Fatalf("missing STRANGSIBLE_TOKEN export in %q", got)
	}
}

func TestSecretsCRUDAndImportExport(t *testing.T) {
	var mu sync.Mutex
	store := map[string][]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ust_secret_tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()

		prefix := "/api/v1/projects/netbsd/secrets"
		if r.URL.Path == prefix {
			switch r.Method {
			case http.MethodGet:
				items := make([]secretItem, 0, len(store))
				for k, v := range store {
					items = append(items, secretItem{Name: k, Values: v, UpdatedAt: time.Now().UTC()})
				}
				_ = json.NewEncoder(w).Encode(secretPage{Items: items})
				return
			case http.MethodPost:
				var req secretRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				if _, exists := store[req.Name]; exists {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"detail": "secret already exists"})
					return
				}
				store[req.Name] = req.Values
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(secretItem{Name: req.Name, Values: req.Values})
				return
			}
		}

		if name, ok := strings.CutPrefix(r.URL.Path, prefix+"/"); ok && name != "" {
			switch r.Method {
			case http.MethodGet:
				vals, exists := store[name]
				if !exists {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(secretItem{Name: name, Values: vals})
				return
			case http.MethodPut:
				if _, exists := store[name]; !exists {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var req secretRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				store[name] = append(store[name], req.Values...)
				_ = json.NewEncoder(w).Encode(secretItem{Name: name, Values: store[name]})
				return
			case http.MethodDelete:
				if _, exists := store[name]; !exists {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				delete(store, name)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	t.Setenv(envURL, srv.URL)
	t.Setenv(envToken, "ust_secret_tok")
	t.Setenv(envProject, "netbsd")

	runCLI := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("strangsible-client %v failed: %v\noutput: %s", args, err, out.String())
		}
		return out.String()
	}

	// Create, Get, Update, Get, Delete
	runCLI("secrets", "create", "proxy_password", "pass1")
	if got := strings.TrimSpace(runCLI("secrets", "get", "proxy_password")); got != "pass1" {
		t.Fatalf("expected pass1, got %q", got)
	}
	runCLI("secrets", "update", "proxy_password", "pass2")
	if got := strings.TrimSpace(runCLI("secrets", "get", "proxy_password")); got != "pass2" {
		t.Fatalf("expected pass2, got %q", got)
	}
	runCLI("secrets", "set", "proxy_password", "pass3")
	if got := strings.TrimSpace(runCLI("secrets", "get", "proxy_password")); got != "pass3" {
		t.Fatalf("expected pass3, got %q", got)
	}
	runCLI("secrets", "delete", "proxy_password")

	// Batch import from local YAML file
	tmpDir := t.TempDir()
	yamlPath := filepath.Join(tmpDir, "strangsible-secrets.yml")
	yamlContent := "proxy_password: s1\nfreshrss_db_password:\n  - old\n  - current\n"
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	out := runCLI("secrets", "import", yamlPath)
	if !strings.Contains(out, "2 created, 0 updated, 0 skipped") {
		t.Fatalf("unexpected import output: %s", out)
	}

	// Re-import without --update skips existing
	out = runCLI("secrets", "import", yamlPath)
	if !strings.Contains(out, "0 created, 0 updated, 2 skipped") {
		t.Fatalf("unexpected re-import output: %s", out)
	}

	// Re-import with --update rotates existing
	out = runCLI("secrets", "import", "--update", yamlPath)
	if !strings.Contains(out, "0 created, 2 updated, 0 skipped") {
		t.Fatalf("unexpected --update import output: %s", out)
	}

	// Export to file with 0600 permissions
	exportPath := filepath.Join(tmpDir, "exported.yml")
	runCLI("secrets", "export", exportPath)
	st, err := os.Stat(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", st.Mode().Perm())
	}
}
