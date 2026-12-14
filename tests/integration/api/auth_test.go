package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/project_manager"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

// newAuthTestServer builds a server with DB-backed users but no token store,
// using the given server configuration.
func newAuthTestServer(t GinkgoTInterface, d *store.DB, serverCfg *cfg.ServerConfig) *api.Server {
	t.Helper()
	apr := ansible_playbook_wrapper.NewAnsible(testTargets, stubExecutor{}, d, zap.NewNop())
	return api.New(serverCfg, &controller.Controller{Applier: apr, Store: d}, &api.Authenticator{Users: d.Users(), Sessions: d.Sessions()}, zap.NewNop())
}

func seedUser(t GinkgoTInterface, users auth.UserStore, name, pw string, roles ...string) {
	t.Helper()
	hash, err := auth.HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword() error: %v", err)
	}
	if err := users.CreateUser(context.Background(), name, hash, roles...); err != nil {
		t.Fatalf("CreateUser() error: %v", err)
	}
}

// setCookieFrom pulls the session cookie out of a response, or nil.
func setCookieFrom(t GinkgoTInterface, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == api.SessionCookie {
			return c
		}
	}
	return nil
}

// loginCookie logs in through the versioned endpoint and returns the cookie.
func loginCookie(t GinkgoTInterface, s *api.Server, user, pw string) *http.Cookie {
	t.Helper()
	rec := postJSON(t, s, "/api/v1/login",
		fmt.Sprintf(`{"username":%q,"password":%q}`, user, pw), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %q: status = %d, body %s", user, rec.Code, rec.Body.String())
	}
	c := setCookieFrom(t, rec)
	if c == nil {
		t.Fatal("login did not set a session cookie")
	}
	return c
}

var _ = Describe("Me Endpoint Without Auth", func() {
	It("reports an unauthenticated identity and keeps the API open", func() {
		s := newTestServer(GinkgoT()) // no user store

		rec := doGet(GinkgoT(), s, "/api/v1/me")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var me meResponse
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeFalse())
		Expect(me.Username).To(BeEmpty())

		// Data endpoints stay open.
		Expect(doGet(GinkgoT(), s, "/api/v1/projects").Code).To(Equal(http.StatusOK))
		assertAPIGone(GinkgoT(), doGet(GinkgoT(), s, "/api/me"), "GET /api/me")
	})
})

var _ = Describe("Me Endpoint With Auth Disabled", func() {
	It("reports unauthenticated and rejects login without hanging", func() {
		d := testutil.OpenDB(GinkgoT(), "server")
		s := newAuthTestServer(GinkgoT(), d, &cfg.ServerConfig{AuthDisable: true})

		rec := doGet(GinkgoT(), s, "/api/v1/me")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var me meResponse
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeFalse())

		// Auth disabled: login must fail clearly, not hang the UI.
		Expect(postJSON(GinkgoT(), s, "/api/v1/login", `{"username":"a","password":"b"}`, nil).Code).
			To(Equal(http.StatusUnauthorized))
		Expect(doGet(GinkgoT(), s, "/api/v1/projects").Code).To(Equal(http.StatusOK))
	})
})

var _ = Describe("Login Flow", func() {
	It("gates the API, issues a session, and closes it on logout", func() {
		d := testutil.OpenDB(GinkgoT(), "server")
		seedUser(GinkgoT(), d.Users(), "alice", "s3cret")
		s := newAuthTestServer(GinkgoT(), d, &cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}})

		// Gated without a session.
		Expect(doGet(GinkgoT(), s, "/api/v1/projects").Code).To(Equal(http.StatusUnauthorized))

		// Wrong password and unknown user get the same 401 (no enumeration).
		for _, body := range []string{
			`{"username":"alice","password":"nope"}`,
			`{"username":"mallory","password":"s3cret"}`,
		} {
			Expect(postJSON(GinkgoT(), s, "/api/v1/login", body, nil).Code).
				To(Equal(http.StatusUnauthorized))
		}
		Expect(postJSON(GinkgoT(), s, "/api/v1/login", `{not json`, nil).Code).
			To(Equal(http.StatusBadRequest))

		// Successful login sets an HttpOnly Lax cookie and returns the identity.
		rec := postJSON(GinkgoT(), s, "/api/v1/login", `{"username":"alice","password":"s3cret"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		c := setCookieFrom(GinkgoT(), rec)
		Expect(c).ToNot(BeNil(), "login did not set a session cookie")
		Expect(c.HttpOnly).To(BeTrue())
		Expect(c.SameSite).To(Equal(http.SameSiteLaxMode))
		var me meResponse
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeTrue())
		Expect(me.Username).To(Equal("alice"))

		h := map[string]string{"Cookie": c.String()}
		rec = getWith(GinkgoT(), s, "/api/v1/me", h)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeTrue())
		Expect(me.Username).To(Equal("alice"))
		Expect(getWith(GinkgoT(), s, "/api/v1/projects", h).Code).To(Equal(http.StatusOK))

		// Health stays open even when auth is on.
		Expect(doGet(GinkgoT(), s, "/api/v1/health").Code).To(Equal(http.StatusOK))

		// Logout kills the session.
		Expect(postJSON(GinkgoT(), s, "/api/v1/logout", "", h).Code).To(Equal(http.StatusOK))
		Expect(getWith(GinkgoT(), s, "/api/v1/projects", h).Code).To(Equal(http.StatusUnauthorized))
	})
})

func newHookAuthTestServer(t GinkgoTInterface, d *store.DB, syncer project_manager.Syncer) *api.Server {
	t.Helper()
	apr := ansible_playbook_wrapper.NewAnsible(testTargets, stubExecutor{}, d, zap.NewNop())
	return api.New(&cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}},
		&controller.Controller{Applier: apr, Store: d, Syncer: syncer},
		&api.Authenticator{Users: d.Users(), Sessions: d.Sessions()}, zap.NewNop())
}

var _ = Describe("Hook With Session", func() {
	It("rejects anonymous calls and accepts the session cookie", func() {
		st := testutil.OpenDB(GinkgoT(), "server")
		seedUser(GinkgoT(), st.Users(), "alice", "s3cret")

		fake := &fakeSyncer{rev: "abc123", changed: true, projects: testTargets}
		s := newHookAuthTestServer(GinkgoT(), st, fake)
		path := "/api/v1/projects/home/hook"

		// Auth on, no credentials: the hook is rejected.
		Expect(postJSON(GinkgoT(), s, path, `{}`, nil).Code).To(Equal(http.StatusUnauthorized))

		c := loginCookie(GinkgoT(), s, "alice", "s3cret")
		rec := postJSON(GinkgoT(), s, path, `{"branch":"develop"}`, map[string]string{"Cookie": c.String()})
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(fake.called).To(Equal(1))
	})
})
