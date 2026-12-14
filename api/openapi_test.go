package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	swag "github.com/swaggo/swag/v2"
	"go.uber.org/zap"
)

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

func (openAPIExecutor) RunPlaybook(context.Context, string, string, string, []string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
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
