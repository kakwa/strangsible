package api_test

import (
	"context"
	"net/http"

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

// Worker tokens are machine-issued tokens the master generates in memory and
// hands to each project's worker at spawn; they authenticate the
// strangsible_secret lookup plugin against this server and are bound to one
// project: they may only use that project's routes.
var _ = Describe("Worker Tokens", func() {
	// newWorkerTokenServer builds an auth-on server over the test projects with
	// a worker-token registry, and seeds one secret per project so the
	// cross-project specs can tell a scope refusal from a missing secret.
	newWorkerTokenServer := func(t GinkgoTInterface) (*api.Server, *auth.WorkerTokens) {
		t.Helper()
		st := testutil.OpenDB(t, "workertokens")
		Expect(st.SyncProjects(context.Background(), testProjects)).To(Succeed())
		t.Cleanup(func() { _ = st.Close() })
		for _, p := range testProjects {
			id, err := st.ProjectID(context.Background(), p.Name)
			Expect(err).ToNot(HaveOccurred())
			Expect(st.AddSecret(context.Background(), store.SecretRecord{
				ProjectID: id, Name: "llama_bearer_key", Values: []string{"sk-" + p.Name},
			})).To(Succeed())
		}
		apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, st, zap.NewNop())
		wt := auth.NewWorkerTokens()
		s := api.New(&cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}},
			&controller.Controller{Applier: apr, Store: st},
			&api.Authenticator{Users: st.Users(), Tokens: st.Tokens(), Sessions: st.Sessions(), WorkerTokens: wt},
			zap.NewNop())
		return s, wt
	}

	It("reads its own project's secrets", func() {
		s, wt := newWorkerTokenServer(GinkgoT())
		tok, err := wt.Token("home")
		Expect(err).ToNot(HaveOccurred())
		rec := getWith(GinkgoT(), s, "/api/v1/projects/home/secrets/llama_bearer_key",
			map[string]string{"Authorization": "Bearer " + tok.Raw})
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
	})

	It("is refused on other projects' routes", func() {
		s, wt := newWorkerTokenServer(GinkgoT())
		tok, err := wt.Token("home")
		Expect(err).ToNot(HaveOccurred())
		rec := getWith(GinkgoT(), s, "/api/v1/projects/edge/secrets/llama_bearer_key",
			map[string]string{"Authorization": "Bearer " + tok.Raw})
		Expect(rec.Code).To(Equal(http.StatusForbidden), "body %s", rec.Body.String())
	})

	It("is refused on owner-global routes", func() {
		s, wt := newWorkerTokenServer(GinkgoT())
		tok, err := wt.Token("home")
		Expect(err).ToNot(HaveOccurred())
		for _, path := range []string{"/api/v1/projects", "/api/v1/tokens"} {
			rec := getWith(GinkgoT(), s, path, map[string]string{"Authorization": "Bearer " + tok.Raw})
			Expect(rec.Code).To(Equal(http.StatusForbidden), "path %s body %s", path, rec.Body.String())
		}
	})

	It("rejects unknown tokens", func() {
		s, _ := newWorkerTokenServer(GinkgoT())
		rec := getWith(GinkgoT(), s, "/api/v1/projects/home/secrets/llama_bearer_key",
			map[string]string{"Authorization": "Bearer stw_unknown"})
		Expect(rec.Code).To(Equal(http.StatusUnauthorized), "body %s", rec.Body.String())
	})

	It("keeps one token per project across spawns", func() {
		_, wt := newWorkerTokenServer(GinkgoT())
		a, err := wt.Token("home")
		Expect(err).ToNot(HaveOccurred())
		b, err := wt.Token("home")
		Expect(err).ToNot(HaveOccurred())
		Expect(b.Raw).To(Equal(a.Raw))
		c, err := wt.Token("edge")
		Expect(err).ToNot(HaveOccurred())
		Expect(c.Raw).ToNot(Equal(a.Raw))
		Expect(c.Project).To(Equal("edge"))
		Expect(c.Owner).To(Equal(auth.WorkerTokenOwner))
	})
})
