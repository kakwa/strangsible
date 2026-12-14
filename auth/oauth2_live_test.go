package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// skipNoKeycloak returns the live Keycloak base URL (e.g.
// http://127.0.0.1:10443) or skips the test.
func skipNoKeycloak(t GinkgoTInterface) string {
	t.Helper()
	base := os.Getenv("STRANGSIBLE_TEST_KEYCLOAK_URL")
	if base == "" {
		t.Skip("STRANGSIBLE_TEST_KEYCLOAK_URL not set")
	}
	return strings.TrimRight(base, "/")
}

var _ = Describe("OAuth2Client live", func() {
	// TestOAuth2LiveProviderWiring checks that the configured Keycloak provider
	// is reachable and that Begin() points the browser at its auth endpoint. The
	// full authorization-code exchange needs a registered client and a browser,
	// which the offline httptest unit tests in oauth2_test.go exercise instead;
	// this live test only validates the environment wiring.
	It("points Begin() at the configured auth endpoint and reaches the provider", func() {
		base := skipNoKeycloak(GinkgoT())
		realm := "master"
		clientID := os.Getenv("STRANGSIBLE_TEST_OAUTH2_CLIENT_ID")
		if clientID == "" {
			clientID = "strangsible"
		}
		// The secret is only consumed by the token exchange, which this test
		// does not perform; a placeholder keeps the constructor's validation happy.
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

		// The provider's auth endpoint must answer (Keycloak returns a login
		// page or an error page; either is a reachable response, not a
		// connection error).
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		state, providerURL := client.Begin()
		Expect(state).ToNot(BeEmpty())
		u, err := url.Parse(providerURL)
		Expect(err).ToNot(HaveOccurred())
		// The state is appended as a query param, so the scheme/host/path of
		// the redirect must still be the configured auth endpoint.
		Expect(u.Scheme + u.Host + u.Path).To(Equal(parseBase(GinkgoT(), client.cfg.AuthURL)))
		Expect(u.Query().Get("state")).To(Equal(state))
		Expect(u.Query().Get("client_id")).To(Equal(clientID))

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, providerURL, nil)
		Expect(err).ToNot(HaveOccurred())
		res, err := http.DefaultClient.Do(req)
		Expect(err).ToNot(HaveOccurred())
		_ = res.Body.Close()
		Expect(res.StatusCode).To(BeNumerically("<", 500))

		// A state that was never issued is refused.
		_, err = client.Complete(ctx, "not-issued", "any-code")
		Expect(errors.Is(err, ErrOAuthState)).To(BeTrue())
	})
})

// parseBase returns the scheme://host/path of a URL, for comparing the
// endpoint a redirect points at.
func parseBase(t GinkgoTInterface, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	Expect(err).ToNot(HaveOccurred())
	return u.Scheme + u.Host + u.Path
}
