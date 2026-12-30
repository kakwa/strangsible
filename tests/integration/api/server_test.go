package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	"go.uber.org/zap"
)

// stubExecutor satisfies ansible_playbook_wrapper.Executor. The HTTP server does not execute
// playbooks; it only records their results in the store.
type stubExecutor struct{}

func (stubExecutor) RunPlaybook(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
	return ansible_playbook_wrapper.Result{}, nil
}

// newTestServer builds a server with the package's standard test projects over
// a fresh test database.
func newTestServer(t GinkgoTInterface) *api.Server {
	t.Helper()
	st := testutil.OpenDB(t, "server")
	syncTestProjects(t, st)
	apr := ansible_playbook_wrapper.NewAnsible(testTargets, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

// request serves one request through the full route table.
func request(t GinkgoTInterface, s *api.Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec
}

func doGet(t GinkgoTInterface, s *api.Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodGet, path, "", nil)
}

func getWith(t GinkgoTInterface, s *api.Server, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodGet, path, "", headers)
}

// jsonHeaders adds the Content-Type the strict binder requires, keeping a
// caller-provided value when one is set.
func jsonHeaders(headers map[string]string) map[string]string {
	if headers["Content-Type"] != "" {
		return headers
	}
	out := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		out[k] = v
	}
	out["Content-Type"] = "application/json"
	return out
}

func postJSON(t GinkgoTInterface, s *api.Server, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodPost, path, body, jsonHeaders(headers))
}

func putJSON(t GinkgoTInterface, s *api.Server, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodPut, path, body, jsonHeaders(headers))
}

func patchJSON(t GinkgoTInterface, s *api.Server, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodPatch, path, body, jsonHeaders(headers))
}

func deleteWith(t GinkgoTInterface, s *api.Server, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return request(t, s, http.MethodDelete, path, "", headers)
}

// assertAPIGone checks that a path formerly served by a flat API alias is no
// longer an API route: unmatched paths fall through to the SPA handler (which
// serves index.html) or are rejected by the router itself.
func assertAPIGone(t GinkgoTInterface, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	ct := rec.Header().Get("Content-Type")
	if rec.Code == http.StatusNotFound || strings.Contains(ct, "text/html") {
		return
	}
	t.Errorf("%s: status = %d, content type = %q; want a 404 or the SPA fallback, not an API response (body %s)",
		label, rec.Code, ct, rec.Body.String())
}
