package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// secretDetail is the shape the API answers with for a single secret: the
// identity, the decrypted values, the settings and the update time.
type secretDetail struct {
	Name      string          `json:"name"`
	Values    []string        `json:"values"`
	Settings  json.RawMessage `json:"settings"`
	UpdatedAt string          `json:"updated_at"`
}

type secretList struct {
	Data []secretDetail `json:"data"`
}

var _ = Describe("Secret Lifecycle Over HTTP", func() {
	const base = "/api/v1/projects/home/secrets"

	It("walks the full lifecycle, values readable by the secret-manager", func() {
		s := newE2EStack(GinkgoT(), "e2e-secrets")
		ctx := context.Background()
		secretManager := s.login(GinkgoT(), "secrets", "secrets-pw")
		auth := sessionAuth(secretManager)

		// Empty at first.
		resp := s.get(GinkgoT(), base, auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		Expect(decodeJSON[secretList](GinkgoT(), resp.Body).Data).To(BeEmpty())

		// Create confirms the identity and echoes the stored values.
		resp = s.post(GinkgoT(), base,
			`{"name":"db_creds","values":["hunter2-e2e"],"settings":{"owner":"team-db"}}`, auth)
		Expect(resp.Status).To(Equal(http.StatusCreated), "body %s", resp.Body)
		created := decodeJSON[secretDetail](GinkgoT(), resp.Body)
		Expect(created.Name).To(Equal("db_creds"))
		Expect(created.Values).To(Equal([]string{"hunter2-e2e"}))
		Expect(created.Settings).To(MatchJSON(`{"owner":"team-db"}`))
		Expect(created.UpdatedAt).ToNot(BeEmpty())

		pid, err := s.Store.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		stored, err := s.Store.Secret(ctx, pid, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(stored.Values).To(Equal([]string{"hunter2-e2e"}))

		// The listing carries name, values, settings and updated_at.
		resp = s.get(GinkgoT(), base, auth)
		Expect(resp.Status).To(Equal(http.StatusOK))
		list := decodeJSON[secretList](GinkgoT(), resp.Body)
		Expect(list.Data).To(HaveLen(1))
		Expect(list.Data[0].Name).To(Equal("db_creds"))
		Expect(list.Data[0].Values).To(Equal([]string{"hunter2-e2e"}))

		// The detail endpoint carries the same identity and values.
		resp = s.get(GinkgoT(), base+"/db_creds", auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		Expect(decodeJSON[secretDetail](GinkgoT(), resp.Body).Values).
			To(Equal([]string{"hunter2-e2e"}))

		// Rotation appends the new value to the secret's list; the response
		// carries the full list.
		resp = s.put(GinkgoT(), base+"/db_creds", `{"values":["s3cr3t-e2e-v2"]}`, auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		Expect(decodeJSON[secretDetail](GinkgoT(), resp.Body).Values).
			To(Equal([]string{"hunter2-e2e", "s3cr3t-e2e-v2"}))
		stored, err = s.Store.Secret(ctx, pid, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(stored.Values).To(Equal([]string{"hunter2-e2e", "s3cr3t-e2e-v2"}))

		// Settings are replaced when the request carries them.
		resp = s.put(GinkgoT(), base+"/db_creds",
			`{"values":["s3cr3t-e2e-v3"],"settings":{"owner":"team-sre"}}`, auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		stored, err = s.Store.Secret(ctx, pid, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(stored.Values).To(Equal([]string{"hunter2-e2e", "s3cr3t-e2e-v2", "s3cr3t-e2e-v3"}))
		Expect(string(stored.Settings)).To(MatchJSON(`{"owner":"team-sre"}`))

		// An update without values is rejected.
		resp = s.put(GinkgoT(), base+"/db_creds", `{"settings":{"owner":"x"}}`, auth)
		Expect(resp.Status).To(Equal(http.StatusBadRequest), "body %s", resp.Body)

		// A duplicate name conflicts within the same project.
		Expect(s.post(GinkgoT(), base, `{"name":"db_creds","values":["other"]}`, auth).Status).
			To(Equal(http.StatusConflict))

		// An invalid name is rejected before it reaches the store.
		resp = s.post(GinkgoT(), base, `{"name":"bad name!","values":["v"]}`, auth)
		Expect(resp.Status).To(Equal(http.StatusBadRequest), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("invalid-secret-name"))

		// Delete removes the secret; a second delete is a 404.
		Expect(s.delete(GinkgoT(), base+"/db_creds", auth).Status).To(Equal(http.StatusNoContent))
		Expect(s.get(GinkgoT(), base+"/db_creds", auth).Status).To(Equal(http.StatusNotFound))
		resp = s.get(GinkgoT(), base, auth)
		Expect(decodeJSON[secretList](GinkgoT(), resp.Body).Data).To(BeEmpty())
	})

	It("scopes secrets per project", func() {
		s := newE2EStack(GinkgoT(), "e2e-secrets-scope")
		auth := sessionAuth(s.login(GinkgoT(), "secrets", "secrets-pw"))

		Expect(s.post(GinkgoT(), "/api/v1/projects/home/secrets",
			`{"name":"shared_name","values":["home-value"]}`, auth).Status).
			To(Equal(http.StatusCreated))
		Expect(s.post(GinkgoT(), "/api/v1/projects/edge/secrets",
			`{"name":"shared_name","values":["edge-value"]}`, auth).Status).
			To(Equal(http.StatusCreated))

		home := decodeJSON[secretList](GinkgoT(), s.get(GinkgoT(), "/api/v1/projects/home/secrets", auth).Body)
		edge := decodeJSON[secretList](GinkgoT(),
			s.get(GinkgoT(), "/api/v1/projects/edge/secrets", auth).Body)
		Expect(home.Data).To(HaveLen(1))
		Expect(edge.Data).To(HaveLen(1))

		// Deleting the home copy leaves the edge one alone.
		Expect(s.delete(GinkgoT(), "/api/v1/projects/home/secrets/shared_name", auth).Status).
			To(Equal(http.StatusNoContent))
		Expect(s.get(GinkgoT(), "/api/v1/projects/home/secrets/shared_name", auth).Status).
			To(Equal(http.StatusNotFound))
		Expect(s.get(GinkgoT(), "/api/v1/projects/edge/secrets/shared_name", auth).Status).
			To(Equal(http.StatusOK))
	})

	It("answers unknown projects and secrets with problem documents", func() {
		s := newE2EStack(GinkgoT(), "e2e-secrets-404")
		auth := sessionAuth(s.login(GinkgoT(), "secrets", "secrets-pw"))

		resp := s.get(GinkgoT(), "/api/v1/projects/nope/secrets", auth)
		Expect(resp.Status).To(Equal(http.StatusNotFound), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("unknown-project"))

		Expect(s.post(GinkgoT(), "/api/v1/projects/home/secrets",
			`{"name":"gone_soon","values":["v"]}`, auth).Status).To(Equal(http.StatusCreated))
		resp = s.get(GinkgoT(), "/api/v1/projects/home/secrets/gone_soon", auth)
		Expect(resp.Status).To(Equal(http.StatusOK))
		Expect(s.delete(GinkgoT(), "/api/v1/projects/home/secrets/gone_soon", auth).Status).
			To(Equal(http.StatusNoContent))
		resp = s.get(GinkgoT(), "/api/v1/projects/home/secrets/gone_soon", auth)
		Expect(resp.Status).To(Equal(http.StatusNotFound), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("unknown-secret"))
	})
})

var _ = Describe("Secret Role Gates", func() {
	It("admits only secret-manager and admin identities to the secrets API", func() {
		s := newE2EStack(GinkgoT(), "e2e-secret-roles")
		const base = "/api/v1/projects/home/secrets"

		anonymous := s.get(GinkgoT(), base, nil)
		Expect(anonymous.Status).To(Equal(http.StatusUnauthorized), "body %s", anonymous.Body)

		viewer := sessionAuth(s.login(GinkgoT(), "viewer", "viewer-pw"))
		Expect(s.get(GinkgoT(), base, viewer).Status).To(Equal(http.StatusForbidden),
			"viewers may not read secrets")
		resp := s.post(GinkgoT(), base, `{"name":"x","values":["v"]}`, viewer)
		Expect(resp.Status).To(Equal(http.StatusForbidden), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("insufficient-role"))

		runner := sessionAuth(s.login(GinkgoT(), "runner", "runner-pw"))
		Expect(s.get(GinkgoT(), base, runner).Status).To(Equal(http.StatusForbidden))
		Expect(s.post(GinkgoT(), base, `{"name":"x","values":["v"]}`, runner).Status).
			To(Equal(http.StatusForbidden))

		// The admin reads and writes secrets too.
		admin := sessionAuth(s.login(GinkgoT(), "admin", "admin-pw"))
		Expect(s.post(GinkgoT(), base, `{"name":"admin_secret","values":["v"]}`, admin).Status).
			To(Equal(http.StatusCreated))
		Expect(s.get(GinkgoT(), base, admin).Status).To(Equal(http.StatusOK))
	})
})
