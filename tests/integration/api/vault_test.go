package api_test

import (
	"encoding/json"
	"net/http"

	"github.com/kakwa/strangsible/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Vault-type secrets store only a KV path; the API never resolves values from
// Vault, so these tests run against the plain store without a live Vault.
var _ = Describe("Vault Secrets API", func() {
	var s *api.Server

	BeforeEach(func() {
		s, _ = newSecretsTestServer(GinkgoT())
	})

	base := "/api/v1/projects/home/secrets"

	It("stores vault rows, details and updates their path, and never returns values", func() {
		// A vault secret stores only its KV path: no value, no setting.
		rec := postJSON(GinkgoT(), s, base, `{"name":"db","type":"vault","path":"projects/home/db"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusCreated), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("value"))
		var created map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &created)).To(Succeed())
		Expect(created["type"]).To(Equal("vault"))
		Expect(created["path"]).To(Equal("projects/home/db"))

		// The list shows the type and path, never a value.
		rec = request(GinkgoT(), s, http.MethodGet, base, "", nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var list struct {
			Data []map[string]any `json:"data"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &list)).To(Succeed())
		Expect(list.Data).To(HaveLen(1))
		Expect(list.Data[0]["type"]).To(Equal("vault"))
		Expect(list.Data[0]["path"]).To(Equal("projects/home/db"))

		// The detail returns the path, never a value: no live Vault is
		// needed, so there is no 503.
		rec = request(GinkgoT(), s, http.MethodGet, base+"/db", "", nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var detail map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &detail)).To(Succeed())
		Expect(detail["name"]).To(Equal("db"))
		Expect(detail["type"]).To(Equal("vault"))
		Expect(detail["path"]).To(Equal("projects/home/db"))

		// The path is the only updatable field of a vault secret; the
		// detail follows it.
		rec = putJSON(GinkgoT(), s, base+"/db", `{"path":"projects/home/db-new"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var updated map[string]any
		Expect(json.Unmarshal(rec.Body.Bytes(), &updated)).To(Succeed())
		Expect(updated["type"]).To(Equal("vault"))
		Expect(updated["path"]).To(Equal("projects/home/db-new"))
		rec = request(GinkgoT(), s, http.MethodGet, base+"/db", "", nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(json.Unmarshal(rec.Body.Bytes(), &detail)).To(Succeed())
		Expect(detail["path"]).To(Equal("projects/home/db-new"))

		// A value on a vault secret is rejected, in both directions.
		rec = putJSON(GinkgoT(), s, base+"/db", `{"value":"x"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())
		rec = postJSON(GinkgoT(), s, base, `{"name":"other","type":"vault","path":"p","value":"x"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())

		// Validation: vault type needs a path, a setting is forbidden, unknown
		// types are rejected.
		rec = postJSON(GinkgoT(), s, base, `{"name":"nopath","type":"vault"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())
		rec = postJSON(GinkgoT(), s, base, `{"name":"settled","type":"vault","path":"p","setting":{"type":"secret","rotation":{"period":"30d"}}}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())
		rec = postJSON(GinkgoT(), s, base, `{"name":"weird","type":"other","value":"v"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusBadRequest), "body %s", rec.Body.String())

		// Delete removes the row.
		Expect(deleteWith(GinkgoT(), s, base+"/db", nil).Code).To(Equal(http.StatusNoContent))
		Expect(doGet(GinkgoT(), s, base+"/db").Code).To(Equal(http.StatusNotFound))
	})

	It("answers 404 for unknown projects and secret names", func() {
		Expect(doGet(GinkgoT(), s, "/api/v1/projects/nope/secrets/db").Code).
			To(Equal(http.StatusNotFound))
		Expect(postJSON(GinkgoT(), s, "/api/v1/projects/nope/secrets",
			`{"name":"db","type":"vault","path":"p"}`, nil).Code).
			To(Equal(http.StatusNotFound))
		Expect(putJSON(GinkgoT(), s, base+"/ghost", `{"path":"p"}`, nil).Code).
			To(Equal(http.StatusNotFound))
	})
})
