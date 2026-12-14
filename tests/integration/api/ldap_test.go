package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/go-ldap/ldap/v3"
	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	cfg "github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

// skipNoLDAPStack returns the plain LDAP URL of the docker-compose stack or
// skips the test. It is the canonical "the stack is up" signal for the live
// authentication suites.
func skipNoLDAPStack(t GinkgoTInterface) string {
	t.Helper()
	url := os.Getenv("STRANGSIBLE_TEST_LDAP_URL")
	if url == "" {
		t.Skip("STRANGSIBLE_TEST_LDAP_URL not set")
	}
	return url
}

// liveLDAPClient builds an LDAP client for the stack's directory, which does
// not allow anonymous reads: the client binds as the admin service account.
func liveLDAPClient(t GinkgoTInterface, url string) *auth.LDAPClient {
	t.Helper()
	client, err := auth.NewLDAPClient(auth.LDAPConfig{
		URL:          url,
		BaseDN:       "dc=example,dc=com",
		BindDN:       "cn=admin,dc=example,dc=com",
		BindPassword: "admin",
		GroupBaseDN:  "ou=groups,dc=example,dc=com",
	})
	Expect(err).ToNot(HaveOccurred())
	return client
}

// newLDAPTestServer builds a server with LDAP login wired to client. roles
// maps directory groups to permission roles; nil leaves every identity an
// admin.
func newLDAPTestServer(t GinkgoTInterface, d *store.DB, client *auth.LDAPClient, roles *auth.RoleSettings) *api.Server {
	t.Helper()
	apr := ansible_playbook_wrapper.NewAnsible(testTargets, stubExecutor{}, d, zap.NewNop())
	return api.New(
		&cfg.ServerConfig{Auth: cfg.AuthConfig{LDAP: cfg.LDAPServerConfig{Enabled: true}}},
		&controller.Controller{Applier: apr, Store: d},
		&api.Authenticator{Users: d.Users(), Sessions: d.Sessions(), LDAP: client, Roles: roles},
		zap.NewNop(),
	)
}

// ensureLDAPTestGroup makes sure the live directory contains the group the
// group-to-role test relies on, creating the group's container OU and the
// group entry when a previous run has not left them. The entries are left in
// place afterwards: on a re-run the repeated operations answer with an
// "already exists" result, which the helper treats as a no-op, keeping it
// idempotent on the stack's persistent volumes.
//
// isAlreadyExists reports whether err is one of the LDAP "already exists"
// results: "entry already exists" (code 68, from a repeated add) or
// "attribute or value exists" (code 20, from a repeated modify/add of a
// value that is already present). go-ldap has no exported sentinels for
// either.
func isAlreadyExists(err error) bool {
	var ldapErr *ldap.Error
	if !errors.As(err, &ldapErr) {
		return false
	}
	return ldapErr.ResultCode == ldap.LDAPResultEntryAlreadyExists ||
		ldapErr.ResultCode == ldap.LDAPResultAttributeOrValueExists
}

func ensureLDAPTestGroup(t GinkgoTInterface, url, groupDN, groupCN, memberDN string) {
	t.Helper()
	conn, err := ldap.DialURL(url)
	Expect(err).ToNot(HaveOccurred())
	defer func() { _ = conn.Close() }()
	Expect(conn.Bind("cn=admin,dc=example,dc=com", "admin")).To(Succeed())

	ouReq := &ldap.AddRequest{DN: "ou=groups,dc=example,dc=com"}
	ouReq.Attribute("objectClass", []string{"top", "organizationalUnit"})
	ouReq.Attribute("ou", []string{"groups"})
	if err = conn.Add(ouReq); err != nil && !isAlreadyExists(err) {
		Expect(err).ToNot(HaveOccurred())
	}

	groupReq := &ldap.AddRequest{DN: groupDN}
	groupReq.Attribute("objectClass", []string{"top", "groupOfNames"})
	groupReq.Attribute("cn", []string{groupCN})
	groupReq.Attribute("member", []string{memberDN})
	err = conn.Add(groupReq)
	if isAlreadyExists(err) {
		// The group exists from an earlier run; make sure the membership
		// is there (a repeated modify/add of a present value answers with
		// code 20, the idempotent outcome).
		modReq := &ldap.ModifyRequest{DN: groupDN}
		modReq.Add("member", []string{memberDN})
		if err = conn.Modify(modReq); err != nil && !isAlreadyExists(err) {
			Expect(err).ToNot(HaveOccurred())
		}
		return
	}
	Expect(err).ToNot(HaveOccurred())
}

var _ = Describe("LDAP Login", func() {
	// TestLoginLDAPNotConfigured covers the handler path without a live
	// directory: the configuration declares LDAP login enabled but no client
	// was constructed, so the endpoint must answer a clear 401 rather than
	// hang or panic.
	It("rejects login when no LDAP client is configured", func() {
		d := testutil.OpenDB(GinkgoT(), "server")
		s := newLDAPTestServer(GinkgoT(), d, nil, nil)

		rec := postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{"username":"strangsible","password":"strangsible"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusUnauthorized), "body %s", rec.Body.String())
	})

	// TestLoginLDAPLive runs the full HTTP round trip against the
	// docker-compose LDAP stack: a successful login issues a session, and
	// wrong credentials and unknown users are refused with identical bodies.
	It("logs a live user in, gates the API, and refuses bad credentials", func() {
		url := skipNoLDAPStack(GinkgoT())
		d := testutil.OpenDB(GinkgoT(), "server")
		s := newLDAPTestServer(GinkgoT(), d, liveLDAPClient(GinkgoT(), url), nil)

		// Gated without a session.
		Expect(doGet(GinkgoT(), s, "/api/v1/projects").Code).To(Equal(http.StatusUnauthorized))

		// Wrong password and unknown user get the same 401 body (no
		// enumeration), and invalid JSON is a 400.
		badPW := postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{"username":"strangsible","password":"nope"}`, nil)
		unknown := postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{"username":"mallory","password":"nope"}`, nil)
		Expect(badPW.Code).To(Equal(http.StatusUnauthorized), "body %s", badPW.Body.String())
		Expect(unknown.Code).To(Equal(http.StatusUnauthorized), "body %s", unknown.Body.String())
		Expect(badPW.Body.String()).To(Equal(unknown.Body.String()))
		Expect(postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{not json`, nil).Code).
			To(Equal(http.StatusBadRequest))

		// Successful login sets the session cookie and returns the identity.
		rec := postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{"username":"strangsible","password":"strangsible"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		c := setCookieFrom(GinkgoT(), rec)
		Expect(c).ToNot(BeNil(), "login did not set a session cookie")
		Expect(c.HttpOnly).To(BeTrue())
		var me meResponse
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeTrue())
		Expect(me.Username).To(Equal("strangsible"))

		// The session carries the identity on later requests.
		h := map[string]string{"Cookie": c.String()}
		rec = getWith(GinkgoT(), s, "/api/v1/me", h)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Authenticated).To(BeTrue())
		Expect(me.Username).To(Equal("strangsible"))
		Expect(getWith(GinkgoT(), s, "/api/v1/projects", h).Code).To(Equal(http.StatusOK))
	})

	// TestLoginLDAPGroupRole checks that directory groups flow into role
	// resolution: the user is a member of a group mapped to "user", so the
	// session (and the login response) carry that role instead of the
	// configured default.
	It("maps the user's directory group to a role", func() {
		url := skipNoLDAPStack(GinkgoT())
		const (
			groupDN  = "cn=strangsible-test-group,ou=groups,dc=example,dc=com"
			groupCN  = "strangsible-test-group"
			memberDN = "uid=strangsible,ou=people,dc=example,dc=com"
		)
		ensureLDAPTestGroup(GinkgoT(), url, groupDN, groupCN, memberDN)

		roles, err := auth.NewRoleSettings("viewer", map[string]string{groupCN: "user"}, nil)
		Expect(err).ToNot(HaveOccurred())
		d := testutil.OpenDB(GinkgoT(), "server")
		s := newLDAPTestServer(GinkgoT(), d, liveLDAPClient(GinkgoT(), url), roles)

		rec := postJSON(GinkgoT(), s, "/api/v1/login/ldap", `{"username":"strangsible","password":"strangsible"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		c := setCookieFrom(GinkgoT(), rec)
		Expect(c).ToNot(BeNil(), "login did not set a session cookie")
		var me meResponse
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Role).To(Equal("user"))

		// The role is fixed for the lifetime of the session.
		rec = getWith(GinkgoT(), s, "/api/v1/me", map[string]string{"Cookie": c.String()})
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(json.NewDecoder(rec.Body).Decode(&me)).To(Succeed())
		Expect(me.Role).To(Equal("user"))
	})
})
