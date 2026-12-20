package api_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/utils/cipher"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh"
)

// newEncryptedStore opens a fresh test database with at-rest encryption on
// and returns the store plus a raw handle for inspecting the stored bytes.
func newEncryptedStore(t GinkgoTInterface, label string) (*store.DB, *sql.DB) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	c, err := cipher.NewFromBase64(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatalf("NewFromBase64() error: %v", err)
	}
	dsn := testutil.TestDSN(t, label)
	st, err := store.Open(context.Background(), dsn, store.WithCipher(c))
	if err != nil {
		t.Fatalf("open encrypted store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, testutil.SQLDB(t, dsn)
}

func encryptedServer(t GinkgoTInterface, st *store.DB) *api.Server {
	t.Helper()
	if err := st.SyncProjects(context.Background(), testProjects); err != nil {
		t.Fatalf("SyncProjects: %v", err)
	}
	apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

// readStoredSecret reads a secret of the home project straight from the
// store and returns its current value (the last of its value list).
func readStoredSecret(t GinkgoTInterface, st *store.DB, name string) string {
	t.Helper()
	ctx := context.Background()
	pid, err := st.ProjectID(ctx, "home")
	Expect(err).ToNot(HaveOccurred())
	secret, err := st.Secret(ctx, pid, name)
	Expect(err).ToNot(HaveOccurred())
	return secret.Values[len(secret.Values)-1]
}

var _ = Describe("Secrets Encrypted At Rest", func() {
	// The API never returns the value, but the store decrypts it on read,
	// and the database row carries only the prefixed ciphertext.
	It("round-trips a secret in the store while the row stays encrypted", func() {
		st, db := newEncryptedStore(GinkgoT(), "enc-secrets")
		s := encryptedServer(GinkgoT(), st)

		const value = "hunter2-plaintext"
		rec := postJSON(GinkgoT(), s, "/api/v1/projects/home/secrets",
			`{"name":"db_password","values":["`+value+`"]}`, nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring(value))

		// The detail endpoint answers without the value.
		rec = doGet(GinkgoT(), s, "/api/v1/projects/home/secrets/db_password")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring(value))
		var got secretValue
		Expect(json.NewDecoder(rec.Body).Decode(&got)).To(Succeed())
		Expect(got.Name).To(Equal("db_password"))

		// The store decrypts on read.
		Expect(readStoredSecret(GinkgoT(), st, "db_password")).To(Equal(value))

		// The raw row is encrypted: prefixed and free of the plaintext.
		var raw string
		Expect(db.QueryRow("SELECT value FROM secrets WHERE name = $1", "db_password").Scan(&raw)).To(Succeed())
		Expect(raw).To(HavePrefix("strangsible:"))
		Expect(raw).ToNot(ContainSubstring(value))
	})
})

var _ = Describe("SSH Keys Encrypted At Rest", func() {
	// Stored private key material is encrypted in the database while the API
	// still derives the fingerprint from the decrypted key.
	It("stores the key encrypted and still derives the fingerprint", func() {
		st, db := newEncryptedStore(GinkgoT(), "enc-ssh")
		s := encryptedServer(GinkgoT(), st)

		// A fresh ed25519 key the CreateSSHKey validation will accept.
		// MarshalPrivateKey type-switches on the concrete key, so pass the
		// private key itself (it implements ssh.Signer), not a wrapped signer.
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		block, err := ssh.MarshalPrivateKey(priv, "")
		Expect(err).ToNot(HaveOccurred())
		keyPEM := string(pem.EncodeToMemory(block))

		rec := postJSON(GinkgoT(), s, "/api/v1/projects/home/ssh-keys",
			`{"name":"deploy","private_key":`+jsonMustMarshal(GinkgoT(), keyPEM)+`}`, nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		var info struct {
			Name        string `json:"name"`
			Fingerprint string `json:"fingerprint"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&info)).To(Succeed())
		Expect(info.Fingerprint).ToNot(BeEmpty(), "the stored material did not decrypt and parse")

		// The raw row is encrypted: prefixed and free of the PEM marker.
		var raw string
		Expect(db.QueryRow("SELECT private_key FROM ssh_keys WHERE name = $1", "deploy").Scan(&raw)).To(Succeed())
		Expect(raw).To(HavePrefix("strangsible:"))
		Expect(raw).ToNot(ContainSubstring("PRIVATE KEY"))
	})
})

var _ = Describe("Unencrypted Secret Rows", func() {
	// strangsible never stores sensitive values in clear: a row without the
	// encrypted prefix (for example one from a database created before
	// encryption) is rejected on read instead of returned as-is.
	It("rejects an unprefixed row on read", func() {
		st, db := newEncryptedStore(GinkgoT(), "enc-unencrypted")
		s := encryptedServer(GinkgoT(), st)

		id, err := st.ProjectID(context.Background(), "home")
		Expect(err).ToNot(HaveOccurred())
		_, err = db.Exec("INSERT INTO secrets (project_id, name, value) VALUES ($1, $2, $3)",
			id, "unencrypted", "old-plaintext")
		Expect(err).ToNot(HaveOccurred())

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/secrets/unencrypted")
		Expect(rec.Code).To(Equal(http.StatusInternalServerError), "body %s", rec.Body.String())
		Expect(rec.Body.String()).To(ContainSubstring("not encrypted"))
	})
})

func jsonMustMarshal(t GinkgoTInterface, v string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %q: %v", v, err)
	}
	return string(b)
}
