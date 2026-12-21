package e2e_test

import (
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Public Endpoints", func() {
	It("answers health without authentication", func() {
		s := newE2EStack(GinkgoT(), "e2e-health")
		resp := s.get(GinkgoT(), "/api/v1/health", nil)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		health := decodeJSON[struct {
			Status string `json:"status"`
		}](GinkgoT(), resp.Body)
		Expect(health.Status).To(Equal("ok"))
	})

	It("lists the enabled login methods", func() {
		s := newE2EStack(GinkgoT(), "e2e-methods")
		resp := s.get(GinkgoT(), "/api/v1/login/methods", nil)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		methods := decodeJSON[struct {
			Methods []string `json:"methods"`
		}](GinkgoT(), resp.Body)
		Expect(methods.Methods).To(ConsistOf("local"))
	})
})

var _ = Describe("Authentication Gating", func() {
	var s *e2EStack

	BeforeEach(func() {
		s = newE2EStack(GinkgoT(), "e2e-gating")
	})

	It("rejects anonymous requests to gated routes", func() {
		for _, path := range []string{
			"/api/v1/projects",
			"/api/v1/me",
			"/api/v1/projects/home/secrets",
			"/api/v1/projects/home/playbooks/site/runs",
		} {
			resp := s.get(GinkgoT(), path, nil)
			Expect(resp.Status).To(Equal(http.StatusUnauthorized), "%s: body %s", path, resp.Body)
			Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("not-authenticated"))
		}
	})

	It("answers the same problem for unknown users and wrong passwords", func() {
		unknown := s.post(GinkgoT(), "/api/v1/login", `{"username":"nobody","password":"x"}`, nil)
		wrong := s.post(GinkgoT(), "/api/v1/login", `{"username":"admin","password":"wrong"}`, nil)
		Expect(unknown.Status).To(Equal(http.StatusUnauthorized), "body %s", unknown.Body)
		Expect(wrong.Status).To(Equal(http.StatusUnauthorized), "body %s", wrong.Body)
		Expect(unknown.problem(GinkgoT()).Detail).To(Equal(wrong.problem(GinkgoT()).Detail),
			"the API must not allow account enumeration")
	})
})

var _ = Describe("Session Lifecycle", func() {
	It("logs in, uses the session and logs out", func() {
		s := newE2EStack(GinkgoT(), "e2e-session")

		cookie := s.login(GinkgoT(), "admin", "admin-pw")
		Expect(cookie).ToNot(BeEmpty())

		me := decodeJSON[struct {
			Authenticated bool   `json:"authenticated"`
			Username      string `json:"username"`
			Role          string `json:"role"`
		}](GinkgoT(), s.get(GinkgoT(), "/api/v1/me", sessionAuth(cookie)).Body)
		Expect(me.Authenticated).To(BeTrue())
		Expect(me.Username).To(Equal("admin"))
		Expect(me.Role).To(Equal("admin"))

		// The session reaches gated routes.
		resp := s.get(GinkgoT(), "/api/v1/projects", sessionAuth(cookie))
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)

		// Logout destroys the session server-side: the old cookie stops
		// working even though it is still sent.
		out := s.post(GinkgoT(), "/api/v1/logout", "", sessionAuth(cookie))
		Expect(out.Status).To(Equal(http.StatusOK), "body %s", out.Body)
		Expect(s.get(GinkgoT(), "/api/v1/me", sessionAuth(cookie)).Status).
			To(Equal(http.StatusUnauthorized))
	})
})

var _ = Describe("Bearer Tokens", func() {
	It("creates a token, uses it and revokes it", func() {
		s := newE2EStack(GinkgoT(), "e2e-tokens")
		cookie := s.login(GinkgoT(), "admin", "admin-pw")

		resp := s.post(GinkgoT(), "/api/v1/tokens", `{"name":"ci","ttl_hours":24}`, sessionAuth(cookie))
		Expect(resp.Status).To(Equal(http.StatusCreated), "body %s", resp.Body)
		created := decodeJSON[struct {
			Raw   string `json:"raw"`
			Token struct {
				Name string `json:"name"`
			} `json:"token"`
		}](GinkgoT(), resp.Body)
		Expect(created.Raw).ToNot(BeEmpty())
		Expect(created.Token.Name).To(Equal("ci"))

		// The token authenticates API calls; /me stays session-only.
		Expect(s.get(GinkgoT(), "/api/v1/projects", bearerAuth(created.Raw)).Status).
			To(Equal(http.StatusOK))
		Expect(s.get(GinkgoT(), "/api/v1/me", bearerAuth(created.Raw)).Status).
			To(Equal(http.StatusUnauthorized))

		// A second token under the same name conflicts.
		Expect(s.post(GinkgoT(), "/api/v1/tokens", `{"name":"ci"}`, sessionAuth(cookie)).Status).
			To(Equal(http.StatusConflict))

		// Viewers cannot create tokens; the admin revokes its own.
		viewer := s.login(GinkgoT(), "viewer", "viewer-pw")
		Expect(s.post(GinkgoT(), "/api/v1/tokens", `{"name":"x"}`, sessionAuth(viewer)).Status).
			To(Equal(http.StatusForbidden))
		Expect(s.delete(GinkgoT(), "/api/v1/tokens/ci", sessionAuth(cookie)).Status).
			To(Equal(http.StatusNoContent))
		Expect(s.get(GinkgoT(), "/api/v1/projects", bearerAuth(created.Raw)).Status).
			To(Equal(http.StatusUnauthorized))
	})
})
