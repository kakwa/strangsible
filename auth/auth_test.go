package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAuth(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Auth Suite")
}

func skipIfNoEnv(t GinkgoTInterface, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Skip(key + " not set")
	}
	return v
}

var _ = Describe("Password hashing", func() {
	It("hashes and verifies a password with argon2id", func() {
		hash, err := HashPassword("correct horse battery staple")
		Expect(err).ToNot(HaveOccurred())
		Expect(hash).To(HavePrefix("$argon2id$v=19$"))
		Expect(VerifyPassword(hash, "correct horse battery staple")).To(BeTrue())
		Expect(VerifyPassword(hash, "wrong")).To(BeFalse())
		Expect(VerifyPassword("", "x")).To(BeFalse())
		Expect(VerifyPassword("not-a-hash", "x")).To(BeFalse())
	})

	It("produces a different salted hash for the same password", func() {
		a, err := HashPassword("same")
		Expect(err).ToNot(HaveOccurred())
		b, err := HashPassword("same")
		Expect(err).ToNot(HaveOccurred())
		Expect(a).ToNot(Equal(b))
		Expect(VerifyPassword(b, "same")).To(BeTrue())
	})

	It("rejects a forged key with foreign parameters", func() {
		hash := "$argon2id$v=19$m=4096,t=2,p=2$MTIzNDU2Nzg5YWJjZGVm$" + strings.Repeat("A", 43)
		Expect(VerifyPassword(hash, "anything")).To(BeFalse())
	})
})

var _ = Describe("Session tokens", func() {
	It("creates a token hash that is stable and not the raw value", func() {
		raw, err := NewSessionToken()
		Expect(err).ToNot(HaveOccurred())
		Expect(raw).To(HaveLen(64))
		Expect(SessionKey(raw)).ToNot(Equal(raw))
		Expect(SessionKey(raw)).To(Equal(SessionKey(raw)))
		Expect(SessionKey("other")).ToNot(Equal(SessionKey(raw)))
	})

	It("issues 64-hex-char tokens that are all unique", func() {
		seen := map[string]bool{}
		for i := 0; i < 100; i++ {
			raw, err := NewSessionToken()
			Expect(err).ToNot(HaveOccurred())
			Expect(len(raw)).To(Equal(64))
			Expect(seen[raw]).To(BeFalse())
			seen[raw] = true
		}
	})
})

var _ = Describe("WorkerTokens", func() {
	It("issues stable per-project tokens, verifies them, and is concurrency-safe", func() {
		w := NewWorkerTokens()

		home, err := w.Token("home")
		Expect(err).ToNot(HaveOccurred())
		Expect(home.Raw).To(HavePrefix(WorkerTokenPrefix))
		Expect(home.Owner).To(Equal(WorkerTokenOwner))
		Expect(home.Project).To(Equal("home"))

		// Re-requesting the same project reuses the registered token.
		again, err := w.Token("home")
		Expect(err).ToNot(HaveOccurred())
		Expect(again.Raw).To(Equal(home.Raw))

		edge, err := w.Token("edge")
		Expect(err).ToNot(HaveOccurred())
		Expect(edge.Raw).ToNot(Equal(home.Raw))

		got, ok := w.Lookup(home.Raw)
		Expect(ok).To(BeTrue())
		Expect(got.Project).To(Equal("home"))
		_, ok = w.Lookup("wst_nope")
		Expect(ok).To(BeFalse())
		_, ok = w.Lookup(home.Raw[:len(home.Raw)-1])
		Expect(ok).To(BeFalse())

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := w.Token("home")
				Expect(err).ToNot(HaveOccurred())
				_, ok := w.Lookup(edge.Raw)
				Expect(ok).To(BeTrue())
			}()
		}
		wg.Wait()
	})
})

// Require reports an error when role does not grant at least min.
func (role Role) Require(min Role) error {
	if role.AtLeast(min) {
		return nil
	}
	return fmt.Errorf("auth: role %q cannot perform this action (requires %q)", role, min)
}

var _ = Describe("ParseRole", func() {
	DescribeTable("parses valid role names",
		func(in string, want Role) {
			got, err := ParseRole(in)
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("none", "none", RoleNone),
		Entry("none trimmed", " None ", RoleNone),
		Entry("machine", "machine", RoleMachine),
		Entry("Machine", "Machine", RoleMachine),
		Entry("viewer", "viewer", RoleViewer),
		Entry("Viewer", "Viewer", RoleViewer),
		Entry("USER trimmed", " USER ", RoleUser),
		Entry("secret-manager", "secret-manager", RoleSecretManager),
		Entry("Secret-Manager trimmed", " Secret-Manager ", RoleSecretManager),
		Entry("admin", "admin", RoleAdmin),
		Entry("viewer trimmed", " viewer ", RoleViewer),
	)

	DescribeTable("rejects invalid role names",
		func(in string) {
			_, err := ParseRole(in)
			Expect(err).To(HaveOccurred())
		},
		Entry("empty", ""),
		Entry("root", "root"),
		Entry("owner", "owner"),
		Entry("superuser", "superuser"),
	)
})

var _ = Describe("Role", func() {
	DescribeTable("ranks roles in order none < viewer < machine < user < secret-manager < admin",
		func(role, min Role, atLeast bool) {
			Expect(role.AtLeast(min)).To(Equal(atLeast))
		},
		Entry("admin >= secret-manager", RoleAdmin, RoleSecretManager, true),
		Entry("admin >= user", RoleAdmin, RoleUser, true),
		Entry("secret-manager >= user", RoleSecretManager, RoleUser, true),
		Entry("secret-manager < admin", RoleSecretManager, RoleAdmin, false),
		Entry("user >= machine", RoleUser, RoleMachine, true),
		Entry("user >= viewer", RoleUser, RoleViewer, true),
		Entry("machine >= viewer", RoleMachine, RoleViewer, true),
		Entry("machine < user", RoleMachine, RoleUser, false),
		Entry("viewer < machine", RoleViewer, RoleMachine, false),
		Entry("viewer < user", RoleViewer, RoleUser, false),
		Entry("user < admin", RoleUser, RoleAdmin, false),
		Entry("viewer >= viewer", RoleViewer, RoleViewer, true),
		Entry("machine >= machine", RoleMachine, RoleMachine, true),
		Entry("none < viewer", RoleNone, RoleViewer, false),
		Entry("none >= none", RoleNone, RoleNone, true),
	)

	It("Require succeeds when the role grants the minimum", func() {
		Expect(RoleUser.Require(RoleViewer)).ToNot(HaveOccurred())
	})

	It("Require fails when the role is below the minimum", func() {
		Expect(RoleViewer.Require(RoleUser)).To(HaveOccurred())
	})
})

var _ = Describe("RoleSettings", func() {
	It("defaults to viewer when no default role is configured", func() {
		rs, err := NewRoleSettings("", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Default).To(Equal(RoleViewer))
		Expect(rs.Resolve("alice", nil)).To(Equal(RoleViewer))
	})

	It("denies identities with no explicit mapping when default is none", func() {
		rs, err := NewRoleSettings("none", map[string]string{"admins": "admin"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Default).To(Equal(RoleNone))
		Expect(rs.Resolve("stranger", nil)).To(Equal(RoleNone))
		Expect(rs.Resolve("stranger", nil).AtLeast(RoleViewer)).To(BeFalse())
		Expect(rs.Resolve("stranger", []string{"admins"})).To(Equal(RoleAdmin))
	})

	It("applies a configured default and never downgrades below it", func() {
		rs, err := NewRoleSettings("admin", map[string]string{"ops": "user"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Resolve("anyone", nil)).To(Equal(RoleAdmin))
		Expect(rs.Resolve("bob", []string{"ops"})).To(Equal(RoleAdmin))
	})

	It("rejects an invalid default or group role", func() {
		_, err := NewRoleSettings("superuser", nil, nil)
		Expect(err).To(HaveOccurred())
		_, err = NewRoleSettings("viewer", map[string]string{"g": "nope"}, nil)
		Expect(err).To(HaveOccurred())
	})

	It("resolves the highest of the default and group roles", func() {
		rs, err := NewRoleSettings("viewer",
			map[string]string{"ops": "user", "admins": "admin", "machines": "machine"},
			nil,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.Resolve("carol", nil)).To(Equal(RoleViewer))
		Expect(rs.Resolve("dave", []string{"ops"})).To(Equal(RoleUser))
		Expect(rs.Resolve("bob", []string{"ops", "admins"})).To(Equal(RoleAdmin))
		Expect(rs.Resolve("alice", []string{"ops", "admins", "machines"})).To(Equal(RoleAdmin))
		Expect(rs.Resolve("carol", []string{"nobody"})).To(Equal(RoleViewer))
		Expect(rs.Resolve("cron", []string{"machines"})).To(Equal(RoleMachine))
	})

	It("resolves admin when settings is nil", func() {
		var rs *RoleSettings
		Expect(rs.Resolve("alice", nil)).To(Equal(RoleAdmin))
	})
})

var _ = Describe("ResolveLocal", func() {
	It("raises the stored roles on top of the default", func() {
		rs, err := NewRoleSettings("viewer", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.ResolveLocal("carol", nil)).To(Equal(RoleViewer))
		Expect(rs.ResolveLocal("bob", []string{"user"})).To(Equal(RoleUser))
		Expect(rs.ResolveLocal("alice", []string{"admin"})).To(Equal(RoleAdmin))
		Expect(rs.ResolveLocal("dave", []string{"viewer", "secret-manager"})).To(Equal(RoleSecretManager))
		Expect(rs.ResolveLocal("erin", []string{"machine"})).To(Equal(RoleMachine))
	})

	It("skips unknown stored role names", func() {
		rs, err := NewRoleSettings("viewer", nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.ResolveLocal("alice", []string{"root", "admin"})).To(Equal(RoleAdmin))
		Expect(rs.ResolveLocal("bob", []string{"nope"})).To(Equal(RoleViewer))
	})

	It("resolves admin when settings is nil regardless of stored roles", func() {
		var rs *RoleSettings
		Expect(rs.ResolveLocal("alice", []string{"viewer"})).To(Equal(RoleAdmin))
	})
})

var _ = Describe("ResolveFor", func() {
	It("raises the global role through a project's group mappings", func() {
		rs, err := NewRoleSettings("viewer",
			map[string]string{"ops": "user"},
			map[string]map[string]string{
				"web": {"ops": "secret-manager", "admins": "admin"},
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleSecretManager))
		Expect(rs.ResolveFor("alice", []string{"ops"}, "db")).To(Equal(RoleUser))
		Expect(rs.ResolveFor("carol", nil, "web")).To(Equal(RoleViewer))
		Expect(rs.ResolveFor("bob", []string{"ops", "admins"}, "web")).To(Equal(RoleAdmin))
		Expect(rs.ResolveFor("bob", []string{"admins"}, "web")).To(Equal(RoleAdmin))
	})

	It("keeps a project without mappings identical to the global resolution", func() {
		rs, err := NewRoleSettings("viewer", map[string]string{"ops": "user"}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleUser))
		Expect(rs.ResolveFor("alice", []string{"ops"}, "")).To(Equal(RoleUser))
	})

	It("rejects an invalid project role", func() {
		_, err := NewRoleSettings("viewer", nil, map[string]map[string]string{
			"web": {"ops": "nope"},
		})
		Expect(err).To(HaveOccurred())
	})

	It("resolves admin when settings is nil", func() {
		var rs *RoleSettings
		Expect(rs.ResolveFor("alice", []string{"ops"}, "web")).To(Equal(RoleAdmin))
	})
})

// newOAuthTestProvider stands up a fake OAuth2 provider with token and userinfo endpoints.
func newOAuthTestProvider(t GinkgoTInterface, claims map[string]interface{}) (authURL, tokenURL, userInfoURL string, tokenSeen *string) {
	t.Helper()
	tokenSeen = new(string)
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("token: parse form: %v", err)
		}
		if r.Form.Get("grant_type") != "authorization_code" {
			t.Errorf("token: grant_type = %q, want authorization_code", r.Form.Get("grant_type"))
		}
		if r.Form.Get("code") == "" {
			t.Error("token: empty code")
		}
		user, pass, hasAuth := r.BasicAuth()
		if !hasAuth {
			user, pass = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		if user == "" || pass == "" {
			t.Error("token: missing client credentials")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"test-token","token_type":"bearer"}`)
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		*tokenSeen = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(claims)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/auth", srv.URL + "/token", srv.URL + "/userinfo", tokenSeen
}

func newOAuthTestClient(t GinkgoTInterface, cfg OAuth2Config) *OAuth2Client {
	t.Helper()
	c, err := NewOAuth2Client(cfg)
	Expect(err).ToNot(HaveOccurred())
	return c
}

var _ = Describe("OAuth2Client", func() {
	base := OAuth2Config{
		ClientID: "id", ClientSecret: "secret",
		AuthURL: "http://a/auth", TokenURL: "http://a/token", UserInfoURL: "http://a/userinfo",
		RedirectURL: "http://app/cb",
	}

	It("accepts a complete configuration", func() {
		_, err := NewOAuth2Client(base)
		Expect(err).ToNot(HaveOccurred())
	})

	DescribeTable("rejects incomplete configs",
		func(mutate func(*OAuth2Config)) {
			cfg := base
			mutate(&cfg)
			_, err := NewOAuth2Client(cfg)
			Expect(err).To(HaveOccurred())
		},
		Entry("missing client_id", func(c *OAuth2Config) { c.ClientID = "" }),
		Entry("missing client_secret", func(c *OAuth2Config) { c.ClientSecret = "" }),
		Entry("missing auth_url", func(c *OAuth2Config) { c.AuthURL = "" }),
		Entry("missing token_url", func(c *OAuth2Config) { c.TokenURL = "" }),
		Entry("missing user_info_url", func(c *OAuth2Config) { c.UserInfoURL = "" }),
		Entry("missing redirect_url", func(c *OAuth2Config) { c.RedirectURL = "" }),
	)

	It("returns a state and an authorization URL with the expected query", func() {
		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: "http://provider/auth", TokenURL: "http://provider/token",
			UserInfoURL: "http://provider/userinfo", RedirectURL: "http://app/cb",
		})
		state, redirect, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(state).ToNot(BeEmpty())
		u, err := url.Parse(redirect)
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Path).To(Equal("/auth"))
		q := u.Query()
		Expect(q.Get("state")).To(Equal(state))
		Expect(q.Get("client_id")).To(Equal("id"))
		Expect(q.Get("redirect_uri")).To(Equal("http://app/cb"))
		Expect(q.Get("response_type")).To(Equal("code"))
		Expect(q.Get("scope")).To(Equal("openid profile email"))
	})

	It("completes the flow, resolves the identity and sends the bearer token", func() {
		authURL, tokenURL, userInfoURL, tokenSeen := newOAuthTestProvider(GinkgoT(), map[string]interface{}{
			"preferred_username": "alice",
			"email":              "alice@example.com",
			"groups":             []string{"ops", "admins"},
		})
		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: authURL, TokenURL: tokenURL, UserInfoURL: userInfoURL,
			RedirectURL: "http://app/cb", GroupsClaim: "groups",
		})
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())

		id, err := c.Complete(context.Background(), state, "auth-code")
		Expect(err).ToNot(HaveOccurred())
		Expect(id.Name).To(Equal("alice"))
		Expect(id.Groups).To(Equal([]string{"ops", "admins"}))
		Expect(*tokenSeen).To(Equal("Bearer test-token"))

		// State is single-use; unknown states are rejected.
		_, err = c.Complete(context.Background(), state, "auth-code")
		Expect(err).To(Equal(ErrOAuthState))
		_, err = c.Complete(context.Background(), "nope", "auth-code")
		Expect(err).To(Equal(ErrOAuthState))
	})

	It("falls back to the sub claim when there is no username claim", func() {
		authURL, tokenURL, userInfoURL, _ := newOAuthTestProvider(GinkgoT(), map[string]interface{}{
			"sub":   "12345",
			"realm": "master",
		})
		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: authURL, TokenURL: tokenURL, UserInfoURL: userInfoURL,
			RedirectURL: "http://app/cb",
		})
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		id, err := c.Complete(context.Background(), state, "code")
		Expect(err).ToNot(HaveOccurred())
		Expect(id.Name).To(Equal("12345"))
	})

	It("reads a groups claim holding a single comma-separated string", func() {
		authURL, tokenURL, userInfoURL, _ := newOAuthTestProvider(GinkgoT(), map[string]interface{}{
			"preferred_username": "bob",
			"groups":             "ops,admins",
		})
		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: authURL, TokenURL: tokenURL, UserInfoURL: userInfoURL,
			RedirectURL: "http://app/cb", GroupsClaim: "groups",
		})
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		id, err := c.Complete(context.Background(), state, "code")
		Expect(err).ToNot(HaveOccurred())
		Expect(id.Groups).To(Equal([]string{"ops", "admins"}))
	})

	It("fails the exchange when there is no username claim at all", func() {
		authURL, tokenURL, userInfoURL, _ := newOAuthTestProvider(GinkgoT(), map[string]interface{}{
			"email": "nobody@example.com",
		})
		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: authURL, TokenURL: tokenURL, UserInfoURL: userInfoURL,
			RedirectURL: "http://app/cb",
		})
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		_, err = c.Complete(context.Background(), state, "code")
		Expect(err).To(Equal(ErrOAuthIdentity))
	})

	It("rejects a state once its TTL has elapsed", func() {
		c := newOAuthTestClient(GinkgoT(), base)
		c.stateTTL = time.Millisecond
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		time.Sleep(5 * time.Millisecond)
		_, err = c.Complete(context.Background(), state, "code")
		Expect(err).To(Equal(ErrOAuthState))
	})

	It("wraps a token endpoint failure as an exchange error", func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
		})
		srv := httptest.NewServer(mux)
		GinkgoT().Cleanup(srv.Close)

		c := newOAuthTestClient(GinkgoT(), OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: srv.URL + "/auth", TokenURL: srv.URL + "/token",
			UserInfoURL: srv.URL + "/userinfo", RedirectURL: "http://app/cb",
		})
		state, _, err := c.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		_, err = c.Complete(context.Background(), state, "code")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exchange"))
	})

	It("shares login state across clients when configured with a common OAuthStateStore", func() {
		authURL, tokenURL, userInfoURL, _ := newOAuthTestProvider(GinkgoT(), map[string]interface{}{
			"preferred_username": "alice",
		})
		cfg := OAuth2Config{
			ClientID: "id", ClientSecret: "secret",
			AuthURL: authURL, TokenURL: tokenURL, UserInfoURL: userInfoURL,
			RedirectURL: "http://app/cb",
		}
		shared := newMemoryOAuthStateStore()
		serverA := newOAuthTestClient(GinkgoT(), cfg)
		serverB := newOAuthTestClient(GinkgoT(), cfg)
		serverA.SetStateStore(shared)
		serverB.SetStateStore(shared)

		state, _, err := serverA.Begin(context.Background())
		Expect(err).ToNot(HaveOccurred())
		id, err := serverB.Complete(context.Background(), state, "code")
		Expect(err).ToNot(HaveOccurred())
		Expect(id.Name).To(Equal("alice"))

		// Replay on either server is rejected once consumed.
		_, err = serverA.Complete(context.Background(), state, "code")
		Expect(err).To(Equal(ErrOAuthState))
	})
})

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
	It("authenticates a live user and rejects wrong credentials", func() {
		url := skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_URL")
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

		_, err = client.Authenticate(ctx, "strangsible", "wrong-password")
		Expect(errors.Is(err, ErrLDAPAuth)).To(BeTrue())

		_, err = client.Authenticate(ctx, "no-such-user", "whatever")
		Expect(errors.Is(err, ErrLDAPAuth)).To(BeTrue())
	})

	It("authenticates over LDAPS with the configured CA file", func() {
		skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_URL")
		caFile := skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_CA_FILE")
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

	It("fails over LDAPS without the CA file", func() {
		skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_URL")
		skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_CA_FILE")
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

	It("resolves the user's group memberships", func() {
		url := skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_LDAP_URL")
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

var _ = Describe("OAuth2Client live", func() {
	It("points Begin() at the configured auth endpoint and reaches the provider", func() {
		base := strings.TrimRight(skipIfNoEnv(GinkgoT(), "STRANGSIBLE_TEST_KEYCLOAK_URL"), "/")
		realm := "master"
		clientID := os.Getenv("STRANGSIBLE_TEST_OAUTH2_CLIENT_ID")
		if clientID == "" {
			clientID = "strangsible"
		}
		secret := os.Getenv("STRANGSIBLE_TEST_OAUTH2_CLIENT_SECRET")
		if secret == "" {
			secret = "placeholder"
		}
		client, err := NewOAuth2Client(OAuth2Config{
			ClientID:     clientID,
			ClientSecret: secret,
			AuthURL:      base + "/realms/" + realm + "/protocol/openid-connect/auth",
			TokenURL:     base + "/realms/" + realm + "/protocol/openid-connect/token",
			UserInfoURL:  base + "/realms/" + realm + "/protocol/openid-connect/userinfo",
			RedirectURL:  "http://127.0.0.1:8080/api/v1/login/oauth2/callback",
		})
		Expect(err).ToNot(HaveOccurred())

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		state, providerURL, err := client.Begin(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(state).ToNot(BeEmpty())
		u, err := url.Parse(providerURL)
		Expect(err).ToNot(HaveOccurred())
		authEndpoint, err := url.Parse(client.cfg.AuthURL)
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Scheme + u.Host + u.Path).To(Equal(authEndpoint.Scheme + authEndpoint.Host + authEndpoint.Path))
		Expect(u.Query().Get("state")).To(Equal(state))
		Expect(u.Query().Get("client_id")).To(Equal(clientID))

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, providerURL, nil)
		Expect(err).ToNot(HaveOccurred())
		res, err := http.DefaultClient.Do(req)
		Expect(err).ToNot(HaveOccurred())
		_ = res.Body.Close()
		Expect(res.StatusCode).To(BeNumerically("<", 500))

		_, err = client.Complete(ctx, "not-issued", "any-code")
		Expect(errors.Is(err, ErrOAuthState)).To(BeTrue())
	})
})
