package api_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh"
)

func testKeyPEM() string {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	block, err := ssh.MarshalPrivateKey(priv, "")
	Expect(err).ToNot(HaveOccurred())
	return string(pem.EncodeToMemory(block))
}

func newSSHKeysTestServer(t GinkgoTInterface) *api.Server {
	t.Helper()
	st := testutil.OpenDB(t, "sshkeys")
	Expect(st.SyncProjects(context.Background(), testProjects)).To(Succeed())
	t.Cleanup(func() { _ = st.Close() })
	apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

var _ = Describe("SSH keys", func() {
	It("lists, creates and deletes ssh keys for a project", func() {
		s := newSSHKeysTestServer(GinkgoT())
		base := "/api/v1/projects/home/ssh-keys"

		rec := doGet(GinkgoT(), s, base)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())

		// Invalid key rejected.
		rec = postJSON(GinkgoT(), s, base, `{"name":"bad","private_key":"not-a-key"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())

		pemKey := testKeyPEM()
		body, _ := json.Marshal(map[string]string{"name": "deploy", "private_key": pemKey})
		rec = postJSON(GinkgoT(), s, base, string(body), nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		var created map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &created)).To(Succeed())
		Expect(created["name"]).To(Equal("deploy"))
		Expect(created["fingerprint"]).NotTo(BeEmpty())

		// Duplicate conflicts.
		rec = postJSON(GinkgoT(), s, base, string(body), nil)
		Expect(rec.Code).To(Equal(http.StatusConflict), "body %s", rec.Body.String())

		rec = doGet(GinkgoT(), s, base)
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Body.String()).To(ContainSubstring("deploy"))
		Expect(rec.Body.String()).NotTo(ContainSubstring("PRIVATE KEY"))

		Expect(deleteWith(GinkgoT(), s, base+"/deploy", nil).Code).To(Equal(http.StatusNoContent))
		Expect(deleteWith(GinkgoT(), s, base+"/deploy", nil).Code).To(Equal(http.StatusNotFound))
	})

	It("returns 404 for unknown project", func() {
		s := newSSHKeysTestServer(GinkgoT())
		Expect(doGet(GinkgoT(), s, "/api/v1/projects/nope/ssh-keys").Code).To(Equal(http.StatusNotFound))
	})
})
