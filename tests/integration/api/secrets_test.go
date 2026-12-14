package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

// newSecretsTestServer builds a server over the standard two-project
// configuration with the projects synced into the store, so the
// project-scoped secret endpoints resolve their project IDs. It returns the
// store as well, for direct lookups.
func newSecretsTestServer(t GinkgoTInterface) (*api.Server, *store.DB) {
	t.Helper()
	st := testutil.OpenDB(t, "secrets")
	if err := st.SyncProjects(context.Background(), testProjects); err != nil {
		t.Fatalf("SyncProjects: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, st, zap.NewNop())
	s := api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
	return s, st
}

var _ = Describe("Secret CRUD", func() {
	It("creates, rotates, and deletes secrets without ever returning values", func() {
		s, st := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"
		ctx := context.Background()

		// Empty at first; the listing never carries values.
		rec := doGet(GinkgoT(), s, base)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		list, _ := decodeList[secretEntry](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(BeEmpty())

		// Create confirms the name and type; the value is never returned.
		rec = postJSON(GinkgoT(), s, base, `{"name":"db_creds","value":"hunter2"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("hunter2"))
		var created secretValue
		Expect(json.NewDecoder(rec.Body).Decode(&created)).To(Succeed())
		Expect(created.Name).To(Equal("db_creds"))
		Expect(created.Type).To(Equal("internal"))
		// The value was stored, though.
		pid, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		stored, _, err := st.ReadSecret(ctx, pid, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(stored).To(Equal("hunter2"))

		// A duplicate name conflicts within the same project; the same name in
		// another project is a different scope.
		Expect(postJSON(GinkgoT(), s, base, `{"name":"db_creds","value":"other"}`, nil).Code).
			To(Equal(http.StatusConflict))
		edge := "/api/v1/projects/edge/secrets"
		rec = postJSON(GinkgoT(), s, edge, `{"name":"db_creds","value":"edge-value"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())

		// The listing shows name and updated_at only, never the value.
		rec = doGet(GinkgoT(), s, base)
		Expect(rec.Code).To(Equal(http.StatusOK))
		list, _ = decodeList[secretEntry](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(HaveLen(1))
		Expect(list[0].Name).To(Equal("db_creds"))
		Expect(list[0].UpdatedAt).ToNot(BeZero())
		Expect(rec.Body.String()).ToNot(ContainSubstring("hunter2"))

		// Rotation replaces the value; the response never carries it.
		rec = putJSON(GinkgoT(), s, base+"/db_creds", `{"name":"ignored","value":"s3cr3t-v2"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("s3cr3t-v2"))
		var rotated secretValue
		Expect(json.NewDecoder(rec.Body).Decode(&rotated)).To(Succeed())
		Expect(rotated.Name).To(Equal("db_creds"))
		stored, _, err = st.ReadSecret(ctx, pid, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(stored).To(Equal("s3cr3t-v2"))

		// Delete removes the secret; a second delete is a 404.
		Expect(deleteWith(GinkgoT(), s, base+"/db_creds", nil).Code).To(Equal(http.StatusNoContent))
		Expect(deleteWith(GinkgoT(), s, base+"/db_creds", nil).Code).To(Equal(http.StatusNotFound))
		Expect(deleteWith(GinkgoT(), s, edge+"/db_creds", nil).Code).To(Equal(http.StatusNoContent))
		rec = doGet(GinkgoT(), s, base)
		list, _ = decodeList[secretEntry](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(BeEmpty())
	})
})

var _ = Describe("Secret Input Validation", func() {
	var s *api.Server

	BeforeEach(func() {
		s, _ = newSecretsTestServer(GinkgoT())
	})

	base := "/api/v1/projects/home/secrets"
	for _, c := range []struct {
		method, path, body string
	}{
		{http.MethodPost, base, `{not json`},
		{http.MethodPost, base, `{"value":"v"}`},
		{http.MethodPost, base, `{"name":"n"}`},
		{http.MethodPost, base, `{"name":"bad name","value":"v"}`},
		{http.MethodPost, base, `{"name":"-lead","value":"v"}`},
		{http.MethodPut, base + "/x", `{not json`},
		{http.MethodPut, base + "/x", `{"value":""}`},
	} {
		It(fmt.Sprintf("%s %s with body %s is rejected", c.method, c.path, c.body), func() {
			rec := request(GinkgoT(), s, c.method, c.path, c.body, nil)
			Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())
		})
	}

	It("answers 404 for unknown projects and secret names", func() {
		Expect(doGet(GinkgoT(), s, "/api/v1/projects/nope/secrets").Code).
			To(Equal(http.StatusNotFound))
		Expect(postJSON(GinkgoT(), s, "/api/v1/projects/nope/secrets", `{"name":"n","value":"v"}`, nil).Code).
			To(Equal(http.StatusNotFound))
		Expect(putJSON(GinkgoT(), s, base+"/nope", `{"value":"v"}`, nil).Code).
			To(Equal(http.StatusNotFound))
		Expect(deleteWith(GinkgoT(), s, base+"/nope", nil).Code).
			To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Secret Session Requirement", func() {
	It("rejects anonymous requests and accepts a session", func() {
		d := testutil.OpenDB(GinkgoT(), "secrets-auth")
		Expect(d.SyncProjects(context.Background(), testProjects)).To(Succeed())
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, d, zap.NewNop())
		s := api.New(&cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}},
			&controller.Controller{Applier: apr, Store: d},
			&api.Authenticator{Users: d.Users(), Tokens: d.Tokens(), Sessions: d.Sessions()}, zap.NewNop())
		GinkgoT().Cleanup(func() { _ = d.Close() })

		base := "/api/v1/projects/home/secrets"

		// With users configured, anonymous requests are rejected before the
		// handler runs.
		Expect(doGet(GinkgoT(), s, base).Code).To(Equal(http.StatusUnauthorized))
		c := loginCookie(GinkgoT(), s, "alice", "s3cret")
		h := map[string]string{"Cookie": c.String()}
		rec := postJSON(GinkgoT(), s, base, `{"name":"n","value":"v"}`, h)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		Expect(getWith(GinkgoT(), s, base, h).Code).To(Equal(http.StatusOK))
	})
})

// secretEntry is the list form of a secret: name and updated_at only.
type secretEntry struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
}

// secretValue is the create/rotation/detail response: the API never returns
// secret values, so it carries the identity, type, version UUID and the
// vault path of a vault-type secret.
type secretValue struct {
	Name string `json:"name"`
	Type string `json:"type"`
	UUID string `json:"uuid"`
	Path string `json:"path"`
}
