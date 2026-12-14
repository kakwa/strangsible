package auth

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// skipNoLDAP returns the live LDAP URL or skips the test. The URL is the
// STRANGSIBLE_TEST_LDAP_URL of the docker-compose stack (e.g. ldap://127.0.0.1:389).
func skipNoLDAP(t GinkgoTInterface) string {
	t.Helper()
	url := os.Getenv("STRANGSIBLE_TEST_LDAP_URL")
	if url == "" {
		t.Skip("STRANGSIBLE_TEST_LDAP_URL not set")
	}
	return url
}

// skipNoLDAPCA returns the absolute path of the stack's test CA file or
// skips the test. The path is exported by scripts/run-with-deps.sh relative
// to the repository root (absolute, because ginkgo -r runs each package from
// its own directory).
func skipNoLDAPCA(t GinkgoTInterface) string {
	t.Helper()
	caFile := os.Getenv("STRANGSIBLE_TEST_LDAP_CA_FILE")
	if caFile == "" {
		t.Skip("STRANGSIBLE_TEST_LDAP_CA_FILE not set")
	}
	return caFile
}

// ensureTestGroup makes sure the live directory contains the group the
// group-resolution tests rely on, creating the group's container OU and the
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

func ensureTestGroup(t GinkgoTInterface, url, adminDN, adminPassword, ouDN, groupDN, groupCN, memberDN string) {
	t.Helper()
	conn, err := ldap.DialURL(url)
	Expect(err).ToNot(HaveOccurred())
	defer func() { _ = conn.Close() }()
	Expect(conn.Bind(adminDN, adminPassword)).To(Succeed())

	ouReq := &ldap.AddRequest{DN: ouDN}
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

var _ = Describe("LDAPClient", func() {
	// TestLDAPAuthenticateLive runs a real authentication round trip against
	// the docker-compose LDAP stack. The directory seeds the uid=strangsible user
	// and does not allow anonymous reads, so the client binds as the admin
	// service account before searching.
	It("authenticates a live user and rejects wrong credentials", func() {
		url := skipNoLDAP(GinkgoT())
		client, err := NewLDAPClient(LDAPConfig{
			URL:          url,
			BaseDN:       "dc=example,dc=com",
			BindDN:       "cn=admin,dc=example,dc=com",
			BindPassword: "admin",
		})
		Expect(err).ToNot(HaveOccurred())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		ident, err := client.Authenticate(ctx, "strangsible", "strangsible")
		Expect(err).ToNot(HaveOccurred())
		Expect(ident.Name).To(Equal("strangsible"))

		// A wrong password is rejected with the sentinel credential error.
		_, err = client.Authenticate(ctx, "strangsible", "wrong-password")
		Expect(errors.Is(err, ErrLDAPAuth)).To(BeTrue())

		// An unknown user is rejected too.
		_, err = client.Authenticate(ctx, "no-such-user", "whatever")
		Expect(errors.Is(err, ErrLDAPAuth)).To(BeTrue())
	})

	// TestLDAPAuthenticateLDAPS runs the same round trip over LDAPS (the
	// stack's 1636 host port). The server presents the stack's committed test
	// certificate, so the client pins the test CA through CAFile instead of
	// trusting the system root CAs.
	It("authenticates over LDAPS with the configured CA file", func() {
		skipNoLDAP(GinkgoT())
		caFile := skipNoLDAPCA(GinkgoT())
		client, err := NewLDAPClient(LDAPConfig{
			URL:          "ldaps://127.0.0.1:1636",
			BaseDN:       "dc=example,dc=com",
			BindDN:       "cn=admin,dc=example,dc=com",
			BindPassword: "admin",
			CAFile:       caFile,
		})
		Expect(err).ToNot(HaveOccurred())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		ident, err := client.Authenticate(ctx, "strangsible", "strangsible")
		Expect(err).ToNot(HaveOccurred())
		Expect(ident.Name).To(Equal("strangsible"))
	})

	// TestLDAPAuthenticateLDAPSWithoutCA is the negative twin of the test
	// above: without a CA file the handshake falls back to the system root
	// CAs, which do not trust the throwaway test CA, so the dial fails before
	// any authentication happens (a transport error, not ErrLDAPAuth).
	It("fails over LDAPS without the CA file", func() {
		skipNoLDAP(GinkgoT())
		skipNoLDAPCA(GinkgoT())
		client, err := NewLDAPClient(LDAPConfig{
			URL:          "ldaps://127.0.0.1:1636",
			BaseDN:       "dc=example,dc=com",
			BindDN:       "cn=admin,dc=example,dc=com",
			BindPassword: "admin",
		})
		Expect(err).ToNot(HaveOccurred())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		_, err = client.Authenticate(ctx, "strangsible", "strangsible")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, ErrLDAPAuth)).To(BeFalse())
	})

	// TestLDAPGroupResolution checks that group memberships are resolved from
	// GroupBaseDN. The group is created at test time (idempotently) instead of
	// being seeded: seed LDIFs are only loaded on the container's first start
	// and the stack's named volumes persist, so an entry added to the seed
	// would silently be absent from an existing stack.
	It("resolves the user's group memberships", func() {
		url := skipNoLDAP(GinkgoT())
		const (
			ouDN     = "ou=groups,dc=example,dc=com"
			groupDN  = "cn=strangsible-test-group,ou=groups,dc=example,dc=com"
			groupCN  = "strangsible-test-group"
			memberDN = "uid=strangsible,ou=people,dc=example,dc=com"
		)
		ensureTestGroup(GinkgoT(), url, "cn=admin,dc=example,dc=com", "admin", ouDN, groupDN, groupCN, memberDN)

		client, err := NewLDAPClient(LDAPConfig{
			URL:          url,
			BaseDN:       "dc=example,dc=com",
			BindDN:       "cn=admin,dc=example,dc=com",
			BindPassword: "admin",
			GroupBaseDN:  ouDN,
		})
		Expect(err).ToNot(HaveOccurred())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		ident, err := client.Authenticate(ctx, "strangsible", "strangsible")
		Expect(err).ToNot(HaveOccurred())
		Expect(ident.Groups).To(ContainElement(groupCN))
	})
})
