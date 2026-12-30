package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/labstack/echo/v5"
	"github.com/moogar0880/problems"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	swag "github.com/swaggo/swag/v2"
	"go.uber.org/zap"
)

func TestApi(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Api Suite")
}

var _ = Describe("problem type URLs", func() {
	It("points at the configured problem_docs_url", func() {
		New(&cfg.ServerConfig{ProblemDocsURL: "https://example.com/problems.md"},
			&controller.Controller{}, nil, zap.NewNop())
		want := "https://example.com/problems.md#unknown-project"
		Expect(problemType("unknown-project")).To(Equal(want))
		Expect(probUnknownProject.new("acme").Type).To(Equal(want))
	})

	It("falls back to the repository docs when problem_docs_url is unset", func() {
		New(&cfg.ServerConfig{}, &controller.Controller{}, nil, zap.NewNop())
		Expect(problemType("internal")).To(Equal(defaultProblemDocsBase + "#internal"))
	})
})

// Minimal view of the generated OpenAPI document: enough to check that swag
// produced a complete 3.1 spec without coupling the test to generated Go
// structs.
type openAPIDoc struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Paths map[string]map[string]struct {
		OperationID string                     `json:"operationId"`
		Responses   map[string]json.RawMessage `json:"responses"`
		RequestBody *struct {
			Content map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	} `json:"paths"`
	Components struct {
		SecuritySchemes map[string]json.RawMessage `json:"securitySchemes"`
		Schemas         map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"schemas"`
	} `json:"components"`
}

var echoParamPattern = regexp.MustCompile(`:([\w]+)`)

type openAPIExecutor struct{}

func (openAPIExecutor) RunPlaybook(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
	return ansible_playbook_wrapper.Result{}, nil
}

// newOpenAPITestServer builds a server with no store: the documentation
// routes under test never read one.
func newOpenAPITestServer(users auth.UserStore, serverCfg *cfg.ServerConfig) *Server {
	projects := []cfg.ProjectConfig{{
		Name: "home",
		Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
		},
	}}
	apr := ansible_playbook_wrapper.NewAnsible(projects, openAPIExecutor{}, nil, zap.NewNop())
	return New(serverCfg, &controller.Controller{Applier: apr}, &Authenticator{Users: users}, zap.NewNop())
}

func openAPIGet(t GinkgoTInterface, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func generatedSpec(t GinkgoTInterface) openAPIDoc {
	t.Helper()
	raw, err := swag.ReadDoc()
	if err != nil {
		t.Fatalf("swag.ReadDoc(): %v", err)
	}
	var spec openAPIDoc
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatalf("decode generated spec: %v", err)
	}
	return spec
}

var _ = Describe("Generated OpenAPI spec", func() {
	It("documents every versioned route and nothing else", func() {
		s := newOpenAPITestServer(nil, &cfg.ServerConfig{AuthDisable: true})
		e := s.Routes()
		spec := generatedSpec(GinkgoT())

		Expect(spec.OpenAPI).To(HavePrefix("3.1"), "openapi = %q, want 3.1.x", spec.OpenAPI)
		Expect(spec.Info.Title).To(Equal("Strangsible API"))
		Expect(spec.Info.Version).To(Equal("v1"))
		Expect(len(spec.Paths)).To(BeNumerically(">=", 18), "want the whole versioned API")

		// Every versioned Echo route must appear in the generated document,
		// and every documented operation must be registered on the router.
		registered := map[string]bool{}
		for _, route := range e.Router().Routes() {
			if route.Method == echo.RouteNotFound {
				continue
			}
			path := echoParamPattern.ReplaceAllString(route.Path, "{$1}")
			method := strings.ToLower(route.Method)
			registered[method+" "+path] = true
			if !strings.HasPrefix(route.Path, apiPrefix+"/") {
				continue
			}
			ops, ok := spec.Paths[path]
			Expect(ok).To(BeTrue(), "path %q is registered but missing from the spec", route.Path)
			if !ok {
				continue
			}
			_, ok = ops[method]
			Expect(ok).To(BeTrue(), "%s %s is registered but missing from the spec", method, path)
		}
		for path, ops := range spec.Paths {
			for method := range ops {
				Expect(registered[method+" "+path]).To(BeTrue(), "%s %s is documented but not registered on the router", method, path)
			}
		}

		// Legacy flat aliases stay out of the document; /api/docs is intentional.
		operationIDs := map[string]string{}
		for path, ops := range spec.Paths {
			if strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, apiPrefix+"/") && path != "/api/docs" {
				Fail(fmt.Sprintf("spec documents legacy path %q", path))
			}
			for method, op := range ops {
				Expect(op.OperationID).NotTo(BeEmpty(), "%s %s has no operationId", method, path)
				if op.OperationID == "" {
					continue
				}
				if previous, duplicate := operationIDs[op.OperationID]; duplicate {
					Fail(fmt.Sprintf("operationId %q is used by %s and %s %s", op.OperationID, previous, method, path))
				}
				operationIDs[op.OperationID] = method + " " + path
				Expect(op.Responses).NotTo(BeEmpty(), "%s %s has no documented responses", method, path)
			}
		}

		hook := spec.Paths[apiPrefix+"/projects/{project}/hook"]["post"]
		Expect(hook.RequestBody).ToNot(BeNil(), "project hook has no request body in the spec")
		media, ok := hook.RequestBody.Content["application/json"]
		Expect(ok && strings.Contains(media.Schema.Ref, "syncRequest")).To(BeTrue(),
			"hook request schema = %+v, want syncRequest", media.Schema)
		name := strings.TrimPrefix(media.Schema.Ref, "#/components/schemas/")
		schema, ok := spec.Components.Schemas[name]
		Expect(ok).To(BeTrue(), "hook request schema %q is missing from components", name)
		_, ok = schema.Properties["branch"]
		Expect(ok).To(BeTrue(), "hook request schema has no \"branch\" property")
		_, ok = spec.Components.SecuritySchemes["userBearer"]
		Expect(ok).To(BeTrue(), "spec does not define the user token security scheme")
	})
})

var _ = Describe("OpenAPI endpoints", func() {
	It("serves the JSON spec at /api/v1/openapi.json", func() {
		s := newOpenAPITestServer(nil, &cfg.ServerConfig{AuthDisable: true})

		rec := openAPIGet(GinkgoT(), s, "/api/v1/openapi.json")
		Expect(rec.Code).To(Equal(http.StatusOK), "spec status, body %s", rec.Body.String())
		Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))
		var spec openAPIDoc
		Expect(json.NewDecoder(rec.Body).Decode(&spec)).To(Succeed())
		Expect(spec.Paths).NotTo(BeEmpty())
	})

	It("serves the Swagger UI page at /api/docs", func() {
		s := newOpenAPITestServer(nil, &cfg.ServerConfig{AuthDisable: true})

		rec := openAPIGet(GinkgoT(), s, "/api/docs")
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Header().Get("Content-Type")).To(HavePrefix("text/html"))
		Expect(rec.Body.String()).To(ContainSubstring("SwaggerUIBundle"))
		// html/template escapes slashes inside the embedded JS string.
		Expect(rec.Body.String()).To(ContainSubstring("api\\/v1\\/openapi.json"))
	})
})

var _ = Describe("OpenAPI docs", func() {
	It("are public when auth is on", func() {
		d := testutil.OpenDB(GinkgoT(), "openapi")
		defer d.Close()
		users := d.Users()
		hash, err := auth.HashPassword("s3cret")
		Expect(err).ToNot(HaveOccurred())
		Expect(users.CreateUser(context.Background(), "alice", hash)).To(Succeed())
		s := newOpenAPITestServer(users, &cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}})

		for _, path := range []string{"/api/docs", "/api/docs/swagger-ui.css", "/api/v1/openapi.json"} {
			Expect(openAPIGet(GinkgoT(), s, path).Code).To(Equal(http.StatusOK), "%s without a session", path)
		}
		Expect(openAPIGet(GinkgoT(), s, "/api/v1/projects").Code).To(Equal(http.StatusUnauthorized))
	})
})

func paginationRequest(project string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, project, nil)
	r.Host = "api.example.com"
	return r
}

var _ = Describe("matchFilter", func() {
	for _, tc := range []struct {
		name  string
		query string
		want  bool
	}{
		{name: "no query", query: "", want: true},
		{name: "empty match", query: "?match=", want: true},
		{name: "case-insensitive substring", query: "?match=web", want: true},
		{name: "uppercase query", query: "?match=WEB-01", want: true},
		{name: "surrounding spaces", query: "?match=%20web%20", want: true},
		{name: "no match", query: "?match=db", want: false},
	} {
		It(tc.name, func() {
			r := paginationRequest("/api/v1/articles" + tc.query)
			Expect(matchFilter(r, "Web-01")).To(Equal(tc.want))
		})
	}
})

var _ = Describe("paginate", func() {
	It("walks first, next and prev cursors preserving other query params", func() {
		items := []uint64{100, 99, 98, 97}
		key := func(v uint64) uint64 { return v }

		first, err := paginate(paginationRequest("/api/v1/articles?limit=2&status=published"), items, 10, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(first.Data).To(Equal([]uint64{100, 99}))
		Expect(first.Links.HasMore).To(BeTrue())
		Expect(first.Links.NextQS).To(HaveKeyWithValue("status", "published"))
		Expect(first.Links.NextQS).To(HaveKeyWithValue("limit", "2"))
		wantNext := encodeCursor(uint64(99), "")
		Expect(first.Links.NextQS["cursor"]).To(Equal(wantNext))

		second, err := paginate(paginationRequest("/api/v1/articles?limit=2&status=published&cursor="+wantNext), items, 10, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(second.Data).To(Equal([]uint64{98, 97}))
		Expect(second.Links.HasMore).To(BeFalse())
		Expect(second.Links.Next).To(BeEmpty())
		Expect(second.Links.NextQS).To(BeEmpty())
		Expect(second.Links.PrevQS["cursor"]).To(Equal(encodeCursor(uint64(98), "prev")))

		back, err := paginate(paginationRequest("/api/v1/articles?limit=2&cursor="+second.Links.PrevQS["cursor"]), items, 10, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(back.Data).To(Equal([]uint64{100, 99}))
	})

	It("rejects a bad query with a 400 error", func() {
		key := func(v uint64) uint64 { return v }
		for _, project := range []string{
			"/api/v1/articles?limit=abc",
			"/api/v1/articles?limit=0",
			"/api/v1/articles?cursor=not-a-cursor",
		} {
			_, err := paginate(paginationRequest(project), []uint64{1}, 10, key)
			Expect(err).ToNot(BeNil(), "paginate(%s) succeeded, want a 400 error", project)
			if err == nil {
				continue
			}
			p, ok := err.(*problems.Problem)
			Expect(ok && p.Status == http.StatusBadRequest).To(BeTrue(),
				"paginate(%s) error = %v, want status 400", project, err)
		}
	})

	It("caps the limit at maxListLimit", func() {
		page, err := paginate(paginationRequest("/api/v1/articles?limit=9999"), []uint64{1}, 10,
			func(v uint64) uint64 { return v })
		Expect(err).ToNot(HaveOccurred())
		Expect(page.Links.Limit).To(Equal(maxListLimit))
	})
})
