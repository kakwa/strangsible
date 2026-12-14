package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/api"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// secretDetailResponse is the create/rotate/read response for secrets: the
// API never returns values, the UUID identifies the current version for
// versioned secrets.
type secretDetailResponse struct {
	Name string `json:"name"`
	UUID string `json:"uuid"`
}

type tickPreviousResponse struct {
	Status  string `json:"status"`
	Current string `json:"current"`
}

type tickRetiredResponse struct {
	Current string `json:"current"`
}

// randomSetting is a setting JSON fragment: type secret, random generator,
// 30d period, two coexisting values.
const randomSetting = `{"type":"secret","generator":{"kind":"random","length":16},"rotation":{"period":"30d","coexisting":2}}`

// readStored reads a secret's value straight from the store: the API never
// returns values, so the tests verify stored values this way.
func readStored(t GinkgoTInterface, st *store.DB, name string) string {
	t.Helper()
	ctx := context.Background()
	pid, err := st.ProjectID(ctx, "home")
	Expect(err).ToNot(HaveOccurred())
	value, _, err := st.ReadSecret(ctx, pid, name)
	Expect(err).ToNot(HaveOccurred())
	return value
}

var _ = Describe("Versioned Secret Read", func() {
	It("reads back legacy and versioned secrets, and keeps companion records internal", func() {
		s, st := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"

		// A legacy secret (no setting) reads back without a UUID; the value
		// is never returned by the API.
		Expect(postJSON(GinkgoT(), s, base, `{"name":"plain","value":"plain-value"}`, nil).Code).
			To(Equal(http.StatusCreated))
		rec := doGet(GinkgoT(), s, base+"/plain")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("plain-value"))
		var plain secretDetailResponse
		Expect(json.NewDecoder(rec.Body).Decode(&plain)).To(Succeed())
		Expect(plain.Name).To(Equal("plain"))
		Expect(plain.UUID).To(BeEmpty())
		Expect(readStored(GinkgoT(), st, "plain")).To(Equal("plain-value"))

		// A versioned secret reads back with the current version UUID, which
		// the create response also carried.
		created := postVersioned(GinkgoT(), s, base, `{"name":"tok","setting":`+randomSetting+`}`)
		Expect(created.UUID).ToNot(BeEmpty())
		rec = doGet(GinkgoT(), s, base+"/tok")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var got secretDetailResponse
		Expect(json.NewDecoder(rec.Body).Decode(&got)).To(Succeed())
		Expect(got.Name).To(Equal("tok"))
		Expect(got.UUID).To(Equal(created.UUID))

		// Companion records are never listed or readable as secrets.
		list := listSecrets(GinkgoT(), s, base)
		Expect(list).To(HaveLen(2), "want the two created secrets only")
		for _, e := range list {
			Expect(e.Name).ToNot(ContainSubstring("__"), "listing leaked a companion record")
		}
		// Companion names are rejected across the API surface, not just on
		// create: their documents (including old values) must stay internal.
		Expect(doGet(GinkgoT(), s, base+"/__setting__tok").Code).To(Equal(http.StatusBadRequest))
		Expect(doGet(GinkgoT(), s, base+"/__old_values__tok").Code).To(Equal(http.StatusBadRequest))
		Expect(postJSON(GinkgoT(), s, base, `{"name":"__setting__x","value":"v"}`, nil).Code).
			To(Equal(http.StatusBadRequest))
		Expect(deleteWith(GinkgoT(), s, base+"/__setting__tok", nil).Code).To(Equal(http.StatusBadRequest))

		// An unknown secret is a 404.
		Expect(doGet(GinkgoT(), s, base+"/nope").Code).To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Generated Secret Create", func() {
	It("generates the first value from every generator kind", func() {
		s, st := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"
		t := GinkgoT()

		// The values are verified in the store: the API never returns them.

		// random: the requested length, from the default alnum charset.
		postVersioned(t, s, base, `{"name":"r","setting":{"type":"secret","generator":{"kind":"random","length":16}}}`)
		v := readStored(t, st, "r")
		Expect(v).To(HaveLen(16), "want length 16")

		// uuid: a parseable v4 UUID.
		postVersioned(t, s, base, `{"name":"u","setting":{"type":"secret","generator":{"kind":"uuid"}}}`)
		_, err := uuid.Parse(readStored(t, st, "u"))
		Expect(err).ToNot(HaveOccurred(), "uuid generator produced %q", readStored(t, st, "u"))

		// hex: 2*length hex chars.
		postVersioned(t, s, base, `{"name":"h","setting":{"type":"secret","generator":{"kind":"hex","length":8}}}`)
		v = readStored(t, st, "h")
		Expect(v).To(HaveLen(16), "want 16 hex chars")
		Expect(isHex(v)).To(BeTrue(), v)

		// base64: decodes to the requested byte length.
		postVersioned(t, s, base, `{"name":"b","setting":{"type":"secret","generator":{"kind":"base64","length":16}}}`)
		v = readStored(t, st, "b")
		dec, err := base64.StdEncoding.DecodeString(v)
		Expect(err).ToNot(HaveOccurred(), "base64 generator produced %q", v)
		Expect(dec).To(HaveLen(16), "want 16 encoded bytes")

		// passphrase: the requested word count, dash-joined.
		postVersioned(t, s, base, `{"name":"p","setting":{"type":"secret","generator":{"kind":"passphrase","words":4}}}`)
		Expect(strings.Split(readStored(t, st, "p"), "-")).To(HaveLen(4), "want 4 dash-joined words")

		// login+password: a JSON object with both halves generated.
		postVersioned(t, s, base, `{"name":"lp","setting":{"type":"login+password","generator":{"login":{"kind":"random","length":8},"password":{"kind":"random","length":12}}}}`)
		var creds struct {
			Login    string `json:"login"`
			Password string `json:"password"`
		}
		v = readStored(t, st, "lp")
		Expect(json.Unmarshal([]byte(v), &creds)).To(Succeed(), "login+password value %q is not an object", v)
		Expect(creds.Login).To(HaveLen(8))
		Expect(creds.Password).To(HaveLen(12))

		// An unknown generator kind with no value to fall back on is a 400.
		Expect(postJSON(t, s, base, `{"name":"bad","setting":{"type":"secret","generator":{"kind":"nope"}}}`, nil).Code).
			To(Equal(http.StatusBadRequest))

		// Every generated secret is version-managed: it reads back with a
		// UUID that the ticker accepts.
		for _, name := range []string{"r", "u", "h", "b", "p", "lp"} {
			rec := doGet(t, s, base+"/"+name)
			Expect(rec.Code).To(Equal(http.StatusOK), name)
			var g secretDetailResponse
			Expect(json.NewDecoder(rec.Body).Decode(&g)).To(Succeed())
			Expect(g.UUID).ToNot(BeEmpty(), "secret %s is not version-managed", name)
			Expect(postJSON(t, s, "/api/v1/projects/home/secret-tickers/"+g.UUID, `{"client":"c"}`, nil).Code).To(Equal(http.StatusNoContent), name)
		}
	})
})

var _ = Describe("Versioned Secret Rotation", func() {
	It("rotates manually and via /rotate, and reports previous and retired versions", func() {
		s, st := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"
		tick := "/api/v1/projects/home/secret-tickers/"
		t := GinkgoT()

		created := postVersioned(t, s, base, `{"name":"tok","setting":`+randomSetting+`}`)
		uuid0 := created.UUID

		// PUT on a versioned secret is a manual rotation: the value is
		// replaced in the store, a new UUID is issued, the old one becomes
		// previous. The response never carries the value.
		rec := putJSON(t, s, base+"/tok", `{"name":"tok","value":"manual-v2"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("manual-v2"))
		var v2 secretDetailResponse
		Expect(json.NewDecoder(rec.Body).Decode(&v2)).To(Succeed())
		Expect(v2.UUID).ToNot(BeEmpty())
		Expect(v2.UUID).ToNot(Equal(uuid0))
		uuid1 := v2.UUID
		Expect(readStored(t, st, "tok")).To(Equal("manual-v2"))

		// The old version ticks as previous, naming the current one.
		rec = postJSON(t, s, tick+uuid0, `{"client":"w1"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var prev tickPreviousResponse
		Expect(json.NewDecoder(rec.Body).Decode(&prev)).To(Succeed())
		Expect(prev.Status).To(Equal("previous"))
		Expect(prev.Current).To(Equal(uuid1))

		// The current version ticks silently.
		Expect(postJSON(t, s, tick+uuid1, `{"client":"w1"}`, nil).Code).To(Equal(http.StatusNoContent))

		// POST /rotate with no body generates a value from the setting. With
		// two coexisting values, uuid0 leaves the valid set.
		rec = postJSON(t, s, base+"/tok/rotate", `{}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var v3 secretDetailResponse
		Expect(json.NewDecoder(rec.Body).Decode(&v3)).To(Succeed())
		Expect(v3.UUID).ToNot(BeEmpty())
		Expect(v3.UUID).ToNot(Equal(uuid1))
		Expect(v3.UUID).ToNot(Equal(uuid0))
		Expect(readStored(t, st, "tok")).To(HaveLen(16), "want the generated length 16")
		uuid2 := v3.UUID

		// uuid0 is now retired: the ticker answers 410 with the current UUID.
		rec = postJSON(t, s, tick+uuid0, `{"client":"w1"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusGone), "body %s", rec.Body.String())
		var gone tickRetiredResponse
		Expect(json.NewDecoder(rec.Body).Decode(&gone)).To(Succeed())
		Expect(gone.Current).To(Equal(uuid2))

		// uuid1 is still valid (second of two coexisting): previous, not gone.
		Expect(postJSON(t, s, tick+uuid1, `{"client":"w1"}`, nil).Code).To(Equal(http.StatusOK))

		// GET reflects the latest rotation.
		var read secretDetailResponse
		Expect(json.NewDecoder(doGet(t, s, base+"/tok").Body).Decode(&read)).To(Succeed())
		Expect(read.UUID).To(Equal(uuid2))
	})
})

var _ = Describe("Rotate Endpoint", func() {
	It("requires a rotation setting, accepts an explicit value, and 404s unknown secrets", func() {
		s, st := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"
		t := GinkgoT()

		// Without a setting the endpoint refuses to generate.
		Expect(postJSON(t, s, base, `{"name":"plain","value":"v"}`, nil).Code).To(Equal(http.StatusCreated))
		Expect(postJSON(t, s, base+"/plain/rotate", `{}`, nil).Code).To(Equal(http.StatusBadRequest))

		// With a setting, an explicit value wins over generation.
		created := postVersioned(t, s, base, `{"name":"tok","setting":`+randomSetting+`}`)
		rec := postJSON(t, s, base+"/tok/rotate", `{"value":"explicit"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).ToNot(ContainSubstring("explicit"))
		var got secretDetailResponse
		Expect(json.NewDecoder(rec.Body).Decode(&got)).To(Succeed())
		Expect(got.UUID).ToNot(Equal(created.UUID))
		Expect(readStored(t, st, "tok")).To(Equal("explicit"))

		// An empty body is accepted: the value is generated.
		Expect(postJSON(t, s, base+"/tok/rotate", ``, nil).Code).To(Equal(http.StatusOK))

		// Unknown secret and unknown project are 404s.
		Expect(postJSON(t, s, base+"/nope/rotate", `{}`, nil).Code).To(Equal(http.StatusNotFound))
		Expect(postJSON(t, s, "/api/v1/projects/nope/secrets/tok/rotate", `{}`, nil).Code).
			To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Secret Ticker Errors", func() {
	It("404s unknown UUIDs and 400s missing or malformed client bodies", func() {
		s, _ := newSecretsTestServer(GinkgoT())
		t := GinkgoT()

		// An unknown UUID is a 404 when the request itself is valid.
		Expect(postJSON(t, s, "/api/v1/projects/home/secret-tickers/"+uuid.NewString(), `{"client":"c"}`, nil).Code).
			To(Equal(http.StatusNotFound))
		// Body validation precedes UUID resolution: a missing client is a
		// 400 even for an unknown UUID.
		Expect(postJSON(t, s, "/api/v1/projects/home/secret-tickers/"+uuid.NewString(), `{}`, nil).Code).
			To(Equal(http.StatusBadRequest))

		// A known UUID needs a client.
		base := "/api/v1/projects/home/secrets"
		created := postVersioned(t, s, base, `{"name":"tok","setting":`+randomSetting+`}`)
		Expect(postJSON(t, s, "/api/v1/projects/home/secret-tickers/"+created.UUID, `{}`, nil).Code).
			To(Equal(http.StatusBadRequest))
		Expect(postJSON(t, s, "/api/v1/projects/home/secret-tickers/"+created.UUID, `{not json`, nil).Code).
			To(Equal(http.StatusBadRequest))

		// A version belongs to exactly one project: the same UUID under
		// another project is a 404, and so is an unknown project.
		Expect(postJSON(t, s, "/api/v1/projects/edge/secret-tickers/"+created.UUID, `{"client":"c"}`, nil).Code).
			To(Equal(http.StatusNotFound))
		Expect(postJSON(t, s, "/api/v1/projects/nope/secret-tickers/"+created.UUID, `{"client":"c"}`, nil).Code).
			To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Versioned Secret Delete", func() {
	It("removes the version index with the secret", func() {
		s, _ := newSecretsTestServer(GinkgoT())
		base := "/api/v1/projects/home/secrets"
		created := postVersioned(GinkgoT(), s, base, `{"name":"tok","setting":`+randomSetting+`}`)

		Expect(deleteWith(GinkgoT(), s, base+"/tok", nil).Code).To(Equal(http.StatusNoContent))
		Expect(doGet(GinkgoT(), s, base+"/tok").Code).To(Equal(http.StatusNotFound))
		Expect(postJSON(GinkgoT(), s, "/api/v1/projects/home/secret-tickers/"+created.UUID, `{"client":"c"}`, nil).Code).
			To(Equal(http.StatusNotFound))
	})
})

// postVersioned posts a create request that carries a setting and returns the
// decoded response, failing the test unless the create succeeded, returned a
// UUID, and did not leak the value.
func postVersioned(t GinkgoTInterface, s *api.Server, base, body string) secretDetailResponse {
	t.Helper()
	rec := postJSON(t, s, base, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST %s = %d, want %d (body %s)", base, rec.Code, http.StatusCreated, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if _, leaked := raw["value"]; leaked {
		t.Fatalf("create response leaked the value: %s", rec.Body.String())
	}
	var got secretDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if got.UUID == "" {
		t.Fatalf("create response carried no UUID: %s", rec.Body.String())
	}
	return got
}

// isHex reports whether s is non-empty and all ASCII hex digits.
func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// listSecrets returns the entries in the project's secret listing.
func listSecrets(t GinkgoTInterface, s *api.Server, base string) []secretEntry {
	t.Helper()
	rec := doGet(t, s, base)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want %d", base, rec.Code, http.StatusOK)
	}
	list, _ := decodeList[secretEntry](t, rec.Body.Bytes())
	return list
}
