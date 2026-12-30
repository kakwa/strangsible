package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestApiIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Api Integration Suite")
}

// testProjects is the standard test configuration: two server-global
// projects, "home" and "edge". Several tests check that their data does not
// leak into each other.
var testProjects = []cfg.ProjectConfig{
	{
		Name: "home",
		Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
			{Name: "other", Playbook: "other.yml", Inventory: "inventory.ini"},
		},
	},
	{
		Name: "edge",
		Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
		},
	},
}

// syncTestProjects syncs the standard test projects into the store. Runs are
// recorded against project and playbook rows resolved by name, so every spec
// that seeds runs needs the rows first.
func syncTestProjects(t GinkgoTInterface, st *store.DB) {
	t.Helper()
	Expect(st.SyncProjects(context.Background(), testProjects)).To(Succeed())
}

// newProjectServer builds a server with both test projects over the store.
func newProjectServer(st *store.DB) *api.Server {
	syncTestProjects(GinkgoT(), st)
	apr := ansible_playbook_wrapper.NewAnsible(testProjects, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

// seedRunAt persists one successful run for a project/playbook/host triple.
func seedRunAt(t GinkgoTInterface, st *store.DB, project, playbook, host string, started time.Time) {
	t.Helper()
	syncTestProjects(t, st)
	if err := st.SaveRun(context.Background(), store.RunInput{
		Run: store.RunRecord{
			Project: project, Playbook: playbook, StartedAt: started,
			FinishedAt: started.Add(time.Second), Success: true, Hosts: 1,
		},
		Hosts: []store.HostRunRecord{{Host: host, Status: "ok", Ok: 1}},
	}); err != nil {
		t.Fatalf("SaveRun() error: %v", err)
	}
}

var _ = Describe("API Routing", func() {
	// No database: the routing specs only exercise the route table and
	// the public docs.
	s := api.New(&cfg.ServerConfig{AuthDisable: true}, nil, nil, zap.NewNop())

	It("answers health on the versioned route", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/health")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var health map[string]string
		Expect(json.Unmarshal(rec.Body.Bytes(), &health)).To(Succeed(), "body %s", rec.Body.String())
		Expect(health["status"]).To(Equal("ok"))
	})

	It("serves the versioned OpenAPI document", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/openapi.json")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
	})

	// Every flat alias of a versioned endpoint, every org-era route and
	// every removed endpoint must fall through to the SPA instead of
	// answering as an API route.
	It("lets flat, org-era and removed aliases fall through to the SPA", func() {
		for _, path := range []string{
			"/api/health", "/api/me", "/api/login", "/api/logout",
			"/api/runs", "/api/v1/runs", "/api/run", "/api/v1/run",
			"/api/stats", "/api/v1/stats", "/api/hosts", "/api/v1/hosts",
			"/api/playbooks", "/api/workers", "/api/sync", "/api/v1/sync",
			"/api/hostkeys", "/api/v1/hostkeys", "/api/ssh/stats", "/api/hostkeys/accept",
			"/api/v1/orgs",
			"/api/v1/orgs/default/projects/home/runs",
			"/api/v1/orgs/default/projects/home/stats",
			"/api/v1/orgs/default/projects/home/ssh/stats",
		} {
			assertAPIGone(GinkgoT(), doGet(GinkgoT(), s, path), "GET "+path)
		}
		for _, path := range []string{
			"/api/run", "/api/v1/run", "/api/sync", "/api/v1/sync",
			"/api/v1/orgs",
			"/api/v1/orgs/default/projects/home/run",
			"/api/v1/orgs/default/projects/home/sync",
			"/api/v1/orgs/default/projects/home/hostkeys/accept",
			"/api/v1/orgs/default/projects/home/hostkeys/reject",
		} {
			assertAPIGone(GinkgoT(), postJSON(GinkgoT(), s, path, `{}`, nil), "POST "+path)
		}
		assertAPIGone(GinkgoT(), deleteWith(GinkgoT(), s, "/api/tokens/ci", nil), "DELETE /api/tokens/ci")
	})
})

var _ = Describe("OpenAPI Document", func() {
	s := api.New(&cfg.ServerConfig{AuthDisable: true}, nil, nil, zap.NewNop())

	It("advertises only versioned paths", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/openapi.json")
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))
		var doc struct {
			OpenAPI string                     `json:"openapi"`
			Paths   map[string]json.RawMessage `json:"paths"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &doc)).To(Succeed())
		Expect(doc.OpenAPI).To(HavePrefix("3."))
		for _, path := range []string{
			"/api/v1/health", "/api/v1/login",
			"/api/v1/projects", "/api/v1/projects/{project}",
			"/api/v1/projects/{project}/hook",
		} {
			_, ok := doc.Paths[path]
			Expect(ok).To(BeTrue(), "spec is missing %s", path)
		}
		for _, path := range []string{"/api/health", "/api/runs", "/api/stats", "/api/v1/orgs"} {
			_, ok := doc.Paths[path]
			Expect(ok).To(BeFalse(), "spec still advertises removed path %s", path)
		}
	})
})

var _ = Describe("Project Resources", func() {
	var s *api.Server

	BeforeEach(func() {
		st := testutil.OpenDB(GinkgoT(), "server")
		s = newProjectServer(st)
	})

	It("lists both projects in name order", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		projects, _ := decodeList[projectInfo](GinkgoT(), rec.Body.Bytes())
		Expect(projects).To(HaveLen(2))
		Expect(projects[0].Name).To(Equal("edge"))
		Expect(projects[1].Name).To(Equal("home"))
		Expect(projects[1].Playbooks).To(HaveLen(2))
	})

	It("carries playbooks and sub-resource links on the project detail", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/edge")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var detail struct {
			Name      string            `json:"name"`
			Playbooks []playbookInfo    `json:"playbooks"`
			Links     map[string]string `json:"links"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &detail)).To(Succeed())
		Expect(detail.Name).To(Equal("edge"))
		Expect(detail.Playbooks).To(HaveLen(1))
		wantLinks := map[string]string{
			"hosts":     "/api/v1/projects/edge/hosts",
			"playbooks": "/api/v1/projects/edge/playbooks",
			"tokens":    "/api/v1/tokens",
			"secrets":   "/api/v1/projects/edge/secrets",
			"hook":      "/api/v1/projects/edge/hook",
		}
		Expect(detail.Links).To(HaveLen(len(wantLinks)))
		for name, want := range wantLinks {
			Expect(detail.Links[name]).To(Equal(want), "link %q", name)
		}
	})

	It("returns 404 for unknown projects", func() {
		for _, path := range []string{
			"/api/v1/projects/nope",
			"/api/v1/projects/nope/hosts",
		} {
			rec := doGet(GinkgoT(), s, path)
			Expect(rec.Code).To(Equal(http.StatusNotFound), "body %s", rec.Body.String())
		}
	})
})

var _ = Describe("Project Scoped Resources", func() {
	var s *api.Server

	BeforeEach(func() {
		st := testutil.OpenDB(GinkgoT(), "server")
		base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		seedRunAt(GinkgoT(), st, "edge", "site", "web1", base)
		seedRunAt(GinkgoT(), st, "home", "site", "web1", base.Add(time.Hour))
		seedRunAt(GinkgoT(), st, "home", "site", "web1", base.Add(2*time.Hour))
		seedRunAt(GinkgoT(), st, "home", "other", "db1", base.Add(3*time.Hour))
		// A newer run in a different project must not consume the scoped
		// endpoint's limit.
		seedRunAt(GinkgoT(), st, "edge", "site", "web1", base.Add(4*time.Hour))
		s = newProjectServer(st)
	})

	hostNames := func(path string) []string {
		rec := doGet(GinkgoT(), s, path)
		Expect(rec.Code).To(Equal(http.StatusOK), "GET %s: body %s", path, rec.Body.String())
		hosts, _ := decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		names := make([]string, 0, len(hosts))
		for _, h := range hosts {
			Expect(h.Project).To(Or(Equal("home"), Equal("edge")))
			names = append(names, h.Project+"/"+h.Name)
		}
		return names
	}

	It("scopes host listings to the project", func() {
		Expect(hostNames("/api/v1/projects/home/hosts")).To(HaveLen(2))
		Expect(hostNames("/api/v1/projects/edge/hosts")).To(Equal([]string{"edge/web1"}))
	})

	It("scopes the playbook listing to the project", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		pbs, _ := decodeList[playbookInfo](GinkgoT(), rec.Body.Bytes())
		Expect(pbs).To(HaveLen(2))
		byName := map[string]playbookInfo{}
		for _, pb := range pbs {
			byName[pb.Name] = pb
		}
		Expect(byName["site"].LastStatus).To(Equal("ok"))
		Expect(byName["site"].LastRunAt).NotTo(BeNil())
		Expect(byName["site"].LastRunID).NotTo(BeZero())
		Expect(byName["site"].Hosts).To(Equal(1))
		Expect(byName["site"].FailedHosts).To(Equal(0))
		Expect(byName["other"].LastStatus).To(Equal("ok"))
	})

	hostRuns := func(path string) []store.HostRunRecord {
		rec := doGet(GinkgoT(), s, path)
		Expect(rec.Code).To(Equal(http.StatusOK), "GET %s: body %s", path, rec.Body.String())
		runs, _ := decodeList[store.HostRunRecord](GinkgoT(), rec.Body.Bytes())
		return runs
	}

	It("scopes host runs to project, playbook and host", func() {
		homeRuns := hostRuns("/api/v1/projects/home/playbooks/site/hosts/web1/runs")
		Expect(homeRuns).To(HaveLen(2))
		for _, run := range homeRuns {
			Expect(run.Project).To(Equal("home"))
			Expect(run.Playbook).To(Equal("site"))
			Expect(run.Host).To(Equal("web1"))
		}
		Expect(hostRuns("/api/v1/projects/home/playbooks/site/hosts/web1/runs?limit=1")).To(HaveLen(1))
		Expect(hostRuns("/api/v1/projects/home/playbooks/site/hosts/db1/runs")).To(BeEmpty())
		edgeRuns := hostRuns("/api/v1/projects/edge/playbooks/site/hosts/web1/runs")
		Expect(edgeRuns).To(HaveLen(2))
		for _, run := range edgeRuns {
			Expect(run.Project).To(Equal("edge"))
			Expect(run.Playbook).To(Equal("site"))
			Expect(run.Host).To(Equal("web1"))
		}
	})

	It("returns 404 for unknown playbooks and projects", func() {
		for _, path := range []string{
			"/api/v1/projects/home/playbooks/nope/hosts/web1/runs",
			"/api/v1/projects/nope/playbooks/site/hosts/web1/runs",
		} {
			rec := doGet(GinkgoT(), s, path)
			Expect(rec.Code).To(Equal(http.StatusNotFound), "body %s", rec.Body.String())
		}
	})
})
