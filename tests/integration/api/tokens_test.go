package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

// newTokenTestServer builds a server with DB-backed user and token stores.
func newTokenTestServer(t GinkgoTInterface, d *store.DB, serverCfg *cfg.ServerConfig) *api.Server {
	t.Helper()
	syncTestProjects(t, d)
	apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, d, zap.NewNop())
	return api.New(serverCfg,
		&controller.Controller{Applier: apr, Store: d},
		&api.Authenticator{Users: d.Users(), Tokens: d.Tokens(), Sessions: d.Sessions()}, zap.NewNop())
}

var _ = Describe("Token CRUD With Session", func() {
	It("creates and revokes tokens while keeping the raw value out of listings", func() {
		d := testutil.OpenDB(GinkgoT(), "server")
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		s := newTokenTestServer(GinkgoT(), d, &cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}})

		c := loginCookie(GinkgoT(), s, "alice", "s3cret")
		h := map[string]string{"Cookie": c.String()}
		base := "/api/v1/tokens"

		// Empty at first.
		rec := getWith(GinkgoT(), s, base, h)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		list, _ := decodeList[*auth.Token](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(BeEmpty())

		// Create returns the raw value exactly once.
		rec = postJSON(GinkgoT(), s, base, `{"name":"ci"}`, h)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		var created struct {
			Raw   string      `json:"raw"`
			Token *auth.Token `json:"token"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&created)).To(Succeed())
		Expect(created.Raw).To(HavePrefix(auth.UserTokenPrefix))
		Expect(created.Token).ToNot(BeNil())
		Expect(created.Token.Name).To(Equal("ci"))

		// Duplicate names conflict for the same owner.
		Expect(postJSON(GinkgoT(), s, base, `{"name":"ci"}`, h).Code).To(Equal(http.StatusConflict))

		// The listing shows the stored record, never the raw value.
		rec = getWith(GinkgoT(), s, base, h)
		Expect(rec.Code).To(Equal(http.StatusOK))
		list, _ = decodeList[*auth.Token](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(HaveLen(1))
		Expect(list[0].Name).To(Equal("ci"))
		Expect(rec.Body.String()).ToNot(ContainSubstring(created.Raw))

		// Tokens are personal: another user's listing is empty and the same
		// name is free for the other owner.
		seedUser(GinkgoT(), d.Users(), "bob", "s3cret")
		bob := loginCookie(GinkgoT(), s, "bob", "s3cret")
		bh := map[string]string{"Cookie": bob.String()}
		rec = getWith(GinkgoT(), s, base, bh)
		Expect(rec.Code).To(Equal(http.StatusOK))
		list, _ = decodeList[*auth.Token](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(BeEmpty())
		Expect(postJSON(GinkgoT(), s, base, `{"name":"ci"}`, bh).Code).To(Equal(http.StatusCreated))

		// Revoke both personal tokens.
		Expect(deleteWith(GinkgoT(), s, base+"/ci", h).Code).To(Equal(http.StatusNoContent))
		Expect(deleteWith(GinkgoT(), s, base+"/ci", h).Code).To(Equal(http.StatusNotFound))
		Expect(deleteWith(GinkgoT(), s, base+"/ci", bh).Code).To(Equal(http.StatusNoContent))
		rec = getWith(GinkgoT(), s, base, h)
		list, _ = decodeList[*auth.Token](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(BeEmpty())

		// Bad input is rejected.
		Expect(postJSON(GinkgoT(), s, base, `{not json`, h).Code).To(Equal(http.StatusBadRequest))
	})
})

var _ = Describe("Token User Requirement", func() {
	It("rejects anonymous requests and accepts a session", func() {
		d := testutil.OpenDB(GinkgoT(), "server")
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		s := newTokenTestServer(GinkgoT(), d, &cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}})
		path := "/api/v1/tokens"

		// With users configured, unauthenticated requests are rejected by the
		// auth middleware before the handler runs.
		Expect(getWith(GinkgoT(), s, path, nil).Code).To(Equal(http.StatusUnauthorized))
		c := loginCookie(GinkgoT(), s, "alice", "s3cret")
		Expect(getWith(GinkgoT(), s, path, map[string]string{"Cookie": c.String()}).Code).
			To(Equal(http.StatusOK))
	})
})

var _ = Describe("Token Bearer", func() {
	var (
		d   *store.DB
		s   *api.Server
		raw string
		h   map[string]string
	)

	BeforeEach(func() {
		d = testutil.OpenDB(GinkgoT(), "server")
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		seedRunAt(GinkgoT(), d, "home", "site", "web1", time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC))
		s = newTokenTestServer(GinkgoT(), d, &cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}})

		var err error
		var tok *auth.Token
		raw, tok, err = d.Tokens().Create(context.Background(), "alice", "cli", 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(tok.Owner).To(Equal("alice"))
		h = map[string]string{"Authorization": "Bearer " + raw}
	})

	It("authenticates with the user token across every project", func() {
		Expect(getWith(GinkgoT(), s, "/api/v1/projects/home/hosts", h).Code).To(Equal(http.StatusOK))
		Expect(getWith(GinkgoT(), s, "/api/v1/projects/edge/hosts", h).Code).To(Equal(http.StatusOK))
		Expect(getWith(GinkgoT(), s, "/api/v1/tokens", h).Code).To(Equal(http.StatusOK))
		rec := getWith(GinkgoT(), s, "/api/v1/projects", h)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		projects, _ := decodeList[projectInfo](GinkgoT(), rec.Body.Bytes())
		Expect(projects).To(HaveLen(2))
	})

	It("accepts the webhook-style X-Strangsible-Token header", func() {
		Expect(getWith(GinkgoT(), s, "/api/v1/projects/home/hosts",
			map[string]string{"X-Strangsible-Token": raw}).Code).To(Equal(http.StatusOK))
	})

	It("keeps /me session-only: a bearer token is not a UI login", func() {
		Expect(getWith(GinkgoT(), s, "/api/v1/me", h).Code).To(Equal(http.StatusUnauthorized))
	})

	It("rejects a wrong bearer value", func() {
		Expect(getWith(GinkgoT(), s, "/api/v1/projects",
			map[string]string{"Authorization": "Bearer wrong"}).Code).To(Equal(http.StatusUnauthorized))
	})

	It("rejects a revoked bearer value", func() {
		Expect(d.Tokens().Remove(context.Background(), "alice", "cli")).To(Succeed())
		Expect(getWith(GinkgoT(), s, "/api/v1/projects/home/hosts", h).Code).To(Equal(http.StatusUnauthorized))
	})
})

var _ = Describe("Token Management Without User Identity", func() {
	It("manages ownerless tokens when no users are configured", func() {
		// No users and auth disabled, but a token store exists: token
		// management works with an ownerless token instead of requiring a
		// user account.
		d := testutil.OpenDB(GinkgoT(), "server")
		s := newTokenTestServer(GinkgoT(), d, &cfg.ServerConfig{AuthDisable: true})
		path := "/api/v1/tokens"

		Expect(getWith(GinkgoT(), s, path, nil).Code).To(Equal(http.StatusOK))
		Expect(postJSON(GinkgoT(), s, path, `{"name":"x"}`, nil).Code).To(Equal(http.StatusCreated))
		Expect(deleteWith(GinkgoT(), s, path+"/x", nil).Code).To(Equal(http.StatusNoContent))
	})
})

var _ = Describe("Token Management With Auth Disabled", func() {
	It("manages tokens anonymously under auth_disable", func() {
		// auth_disable keeps the API open even with accounts present, so token
		// management no longer needs a session or user token.
		d := testutil.OpenDB(GinkgoT(), "auth-disabled")
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, d, zap.NewNop())
		s := api.New(&cfg.ServerConfig{AuthDisable: true},
			&controller.Controller{Applier: apr, Store: d},
			&api.Authenticator{Users: d.Users(), Tokens: d.Tokens(), Sessions: d.Sessions()}, zap.NewNop())

		Expect(doGet(GinkgoT(), s, "/api/v1/me").Code).To(Equal(http.StatusOK))
		path := "/api/v1/tokens"
		Expect(postJSON(GinkgoT(), s, path, `{"name":"ci"}`, nil).Code).To(Equal(http.StatusCreated))
		rec := getWith(GinkgoT(), s, path, nil)
		Expect(rec.Code).To(Equal(http.StatusOK))
		list, _ := decodeList[*auth.Token](GinkgoT(), rec.Body.Bytes())
		Expect(list).To(HaveLen(1))
		Expect(list[0].Name).To(Equal("ci"))
		Expect(deleteWith(GinkgoT(), s, path+"/ci", nil).Code).To(Equal(http.StatusNoContent))
	})
})

var _ = Describe("Token Management Without Store", func() {
	It("reports token storage as unavailable instead of panicking", func() {
		// No users, no tokens: auth is off, the endpoints report that token
		// storage is unavailable instead of panicking.
		s := newTestServer(GinkgoT())
		path := "/api/v1/tokens"

		Expect(getWith(GinkgoT(), s, path, nil).Code).To(Equal(http.StatusServiceUnavailable))
		Expect(postJSON(GinkgoT(), s, path, `{"name":"x"}`, nil).Code).To(Equal(http.StatusServiceUnavailable))
		Expect(deleteWith(GinkgoT(), s, path+"/x", nil).Code).To(Equal(http.StatusServiceUnavailable))
	})
})
