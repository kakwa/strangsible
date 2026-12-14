package vault

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestVault(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Vault Suite")
}

// fakeVault plays the two endpoints the client uses: the AppRole login and
// the KV v2 secret at "secret/demo". It records the requests so tests can
// assert on the headers and bodies.
type fakeVault struct {
	*httptest.Server

	logins     atomic.Int64
	kvToken    atomic.Value // last X-Vault-Token seen on a KV request
	sawNS      atomic.Bool
	sawToken   atomic.Bool
	data       map[string]string
	missing    bool
	failStatus atomic.Int32
}

func newFakeVault(t GinkgoTInterface, data map[string]string) *fakeVault {
	t.Helper()
	f := &fakeVault{
		data:    data,
		missing: data == nil,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/auth/approle/login":
			f.logins.Add(1)
			body, _ := io.ReadAll(r.Body)
			var creds map[string]string
			_ = json.Unmarshal(body, &creds)
			if creds["role_id"] != "role-1" || creds["secret_id"] != "secret-1" {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"errors":["invalid role or secret ID"]}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"auth": map[string]any{"client_token": "tok-1", "lease_duration": 3600},
			})
		case strings.HasPrefix(r.URL.Path, "/v1/secret/data/"):
			if f.failStatus.Load() != 0 {
				w.WriteHeader(int(f.failStatus.Load()))
				io.WriteString(w, `{"errors":["boom"]}`)
				return
			}
			if token := r.Header.Get("X-Vault-Token"); token != "" {
				f.sawToken.Store(true)
				f.kvToken.Store(token)
			}
			if ns := r.Header.Get("X-Vault-Namespace"); ns != "" {
				f.sawNS.Store(true)
			}
			if f.missing {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"errors":["no secret"]}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"data": f.data, "metadata": map[string]any{"version": 1}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeVault) lastToken() string {
	if v := f.kvToken.Load(); v != nil {
		return v.(string)
	}
	return ""
}

func newTestClient(t GinkgoTInterface, f *fakeVault, namespace string) *Client {
	t.Helper()
	v := cfg.VaultConfig{
		Addr:      f.URL,
		Namespace: namespace,
		KV:        "secret",
		AuthMount: "approle",
		RoleID:    "role-1",
		SecretID:  "secret-1",
	}
	c, err := New(v)
	Expect(err).ToNot(HaveOccurred())
	return c
}

var _ = Describe("New", func() {
	It("resolves AppRole credentials from files", func() {
		dir := GinkgoT().TempDir()
		roleFile := filepath.Join(dir, "role_id")
		secretFile := filepath.Join(dir, "secret_id")
		Expect(os.WriteFile(roleFile, []byte("file-role\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(secretFile, []byte("file-secret\n"), 0o600)).To(Succeed())
		c, err := New(cfg.VaultConfig{
			Addr: "http://127.0.0.1:8200",
			KV:   "secret", AuthMount: "approle",
			RoleIDFile: roleFile, SecretIDFile: secretFile,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(c.roleID).To(Equal("file-role"))
		Expect(c.secretID).To(Equal("file-secret"))
	})

	It("rejects missing AppRole credentials", func() {
		_, err := New(cfg.VaultConfig{Addr: "http://127.0.0.1:8200", KV: "secret", AuthMount: "approle"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("role_id"))
	})
})

var _ = Describe("ReadKV", func() {
	It("reads a secret with the AppRole token and namespace header", func() {
		f := newFakeVault(GinkgoT(), map[string]string{"a": "1", "b": "2"})
		c := newTestClient(GinkgoT(), f, "admin")
		data, err := c.ReadKV(context.Background(), "demo/site")
		Expect(err).ToNot(HaveOccurred())
		Expect(data).To(HaveLen(2))
		Expect(data["a"]).To(Equal("1"))
		Expect(data["b"]).To(Equal("2"))
		Expect(f.sawToken.Load()).To(BeTrue())
		Expect(f.lastToken()).To(Equal("tok-1"))
		Expect(f.sawNS.Load()).To(BeTrue())
		Expect(f.logins.Load()).To(Equal(int64(1)))
	})

	It("escapes nested path segments", func() {
		f := newFakeVault(GinkgoT(), map[string]string{"a": "1"})
		c := newTestClient(GinkgoT(), f, "")
		_, err := c.ReadKV(context.Background(), "projects/my project")
		Expect(err).ToNot(HaveOccurred())
	})

	It("returns ErrNotFound when no secret exists at the path", func() {
		f := newFakeVault(GinkgoT(), nil)
		c := newTestClient(GinkgoT(), f, "")
		_, err := c.ReadKV(context.Background(), "absent")
		Expect(errors.Is(err, ErrNotFound)).To(BeTrue())
	})

	It("surfaces upstream HTTP errors", func() {
		f := newFakeVault(GinkgoT(), map[string]string{"a": "1"})
		f.failStatus.Store(http.StatusForbidden)
		c := newTestClient(GinkgoT(), f, "")
		_, err := c.ReadKV(context.Background(), "demo")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Code: 403"))
	})

	It("caches the AppRole token across reads", func() {
		f := newFakeVault(GinkgoT(), map[string]string{"a": "1"})
		c := newTestClient(GinkgoT(), f, "")
		for i := 0; i < 3; i++ {
			_, err := c.ReadKV(context.Background(), "demo")
			Expect(err).ToNot(HaveOccurred(), "ReadKV %d", i)
		}
		Expect(f.logins.Load()).To(Equal(int64(1)))
	})

	It("surfaces AppRole login failures", func() {
		f := newFakeVault(GinkgoT(), map[string]string{})
		c := newTestClient(GinkgoT(), f, "")
		// Replace the role ID so the login is rejected.
		c.roleID = "wrong"
		_, err := c.ReadKV(context.Background(), "demo")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("AppRole login"))
	})
})
