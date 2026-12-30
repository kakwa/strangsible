// Package e2e_test holds the end-to-end suite: the full server stack (store,
// authentication, controller) is booted in-process and served over a real TCP
// listener, and every scenario drives it with a real http.Client. This
// complements tests/integration/api, which exercises the handlers through
// in-process httptest.ResponseRecorder calls: here the cookies, bearer
// headers and status lines travel a real connection.
package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/auth"
	cfg "github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "E2E Suite")
}

// e2eProjects is the two-project configuration every stack is seeded with.
var e2eProjects = []cfg.ProjectConfig{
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

// stubExecutor satisfies ansible_playbook_wrapper.Executor. The API server
// never executes playbooks itself; it only records their results.
type stubExecutor struct{}

func (stubExecutor) RunPlaybook(context.Context, string, string, string, bool, ...string) (ansible_playbook_wrapper.Result, error) {
	return ansible_playbook_wrapper.Result{}, nil
}

type enqueueCall struct {
	project  string
	playbook string
	runID    uuid.UUID
	check    bool
}

// recordingEnqueuer stands in for the job queue: it records the trigger calls
// and can be told to fail with a canned error (the in-flight guard).
type recordingEnqueuer struct {
	calls []enqueueCall
	err   error
}

func (e *recordingEnqueuer) EnqueueRun(_ context.Context, project, playbook string, runID uuid.UUID, check bool) (string, error) {
	e.calls = append(e.calls, enqueueCall{project, playbook, runID, check})
	if e.err != nil {
		return "", e.err
	}
	return "job-1", nil
}

// e2EStack is the full server stack served over real HTTP for one test.
type e2EStack struct {
	Store   *store.DB
	URL     string
	Enqueue *recordingEnqueuer
	client  *http.Client
}

// newE2EStack boots the full stack over a fresh test database and serves it
// on a real TCP port. Four local accounts are seeded (admin, viewer,
// secret-manager and user) so the role gates can be exercised over HTTP.
func newE2EStack(t GinkgoTInterface, label string) *e2EStack {
	t.Helper()
	st := testutil.OpenDB(t, label)
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SyncProjects(context.Background(), e2eProjects); err != nil {
		t.Fatalf("SyncProjects: %v", err)
	}
	seedUser(t, st.Users(), "admin", "admin-pw", "admin")
	seedUser(t, st.Users(), "viewer", "viewer-pw", "viewer")
	seedUser(t, st.Users(), "secrets", "secrets-pw", "secret-manager")
	seedUser(t, st.Users(), "runner", "runner-pw", "user")
	roles, err := auth.NewRoleSettings("viewer", nil, nil)
	if err != nil {
		t.Fatalf("NewRoleSettings: %v", err)
	}
	apr := ansible_playbook_wrapper.NewAnsible(e2eProjects, stubExecutor{}, st, zap.NewNop())
	enq := &recordingEnqueuer{}
	s := api.New(
		&cfg.ServerConfig{Auth: cfg.AuthConfig{Local: cfg.LocalAuthConfig{Enabled: true}}},
		&controller.Controller{Applier: apr, Store: st, Enqueuer: enq},
		&api.Authenticator{Users: st.Users(), Tokens: st.Tokens(), Sessions: st.Sessions(), Roles: roles},
		zap.NewNop(),
	)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	return &e2EStack{Store: st, URL: srv.URL, Enqueue: enq, client: &http.Client{Timeout: 15 * time.Second}}
}

// seedUser creates a local account with the given roles.
func seedUser(t GinkgoTInterface, users auth.UserStore, name, pw string, roles ...string) {
	t.Helper()
	hash, err := auth.HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword() error: %v", err)
	}
	if err := users.CreateUser(context.Background(), name, hash, roles...); err != nil {
		t.Fatalf("CreateUser() error: %v", err)
	}
}

// apiResponse is one HTTP exchange against the stack.
type apiResponse struct {
	Status  int
	Body    string
	Header  http.Header
	Cookies []*http.Cookie
}

// problem decodes the RFC 9457 problem document every API error carries.
func (r apiResponse) problem(t GinkgoTInterface) problemDoc {
	t.Helper()
	var p problemDoc
	if err := json.Unmarshal([]byte(r.Body), &p); err != nil {
		t.Fatalf("decode problem document %q: %v", r.Body, err)
	}
	return p
}

type problemDoc struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

// do performs one request over real HTTP. headers carries the authentication
// (sessionAuth/bearerAuth helpers) and anything else the test needs.
func (s *e2EStack) do(t GinkgoTInterface, method, path, body string, headers map[string]string) apiResponse {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, s.URL+path, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return apiResponse{Status: resp.StatusCode, Body: string(b), Header: resp.Header, Cookies: resp.Cookies()}
}

func (s *e2EStack) get(t GinkgoTInterface, path string, headers map[string]string) apiResponse {
	t.Helper()
	return s.do(t, http.MethodGet, path, "", headers)
}

func (s *e2EStack) post(t GinkgoTInterface, path, body string, headers map[string]string) apiResponse {
	t.Helper()
	return s.do(t, http.MethodPost, path, body, headers)
}

func (s *e2EStack) put(t GinkgoTInterface, path, body string, headers map[string]string) apiResponse {
	t.Helper()
	return s.do(t, http.MethodPut, path, body, headers)
}

func (s *e2EStack) delete(t GinkgoTInterface, path string, headers map[string]string) apiResponse {
	t.Helper()
	return s.do(t, http.MethodDelete, path, "", headers)
}

// login signs in over HTTP and returns the session cookie value.
func (s *e2EStack) login(t GinkgoTInterface, username, password string) string {
	t.Helper()
	resp := s.post(t, "/api/v1/login",
		fmt.Sprintf(`{"username":%q,"password":%q}`, username, password), nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("login %q: status = %d, body %s", username, resp.Status, resp.Body)
	}
	for _, c := range resp.Cookies {
		if c.Name == api.SessionCookie {
			return c.Value
		}
	}
	t.Fatalf("login %q did not set a session cookie", username)
	return ""
}

// sessionAuth builds the Cookie header carrying a session.
func sessionAuth(cookie string) map[string]string {
	return map[string]string{"Cookie": api.SessionCookie + "=" + cookie}
}

// bearerAuth builds the Authorization header carrying an API token.
func bearerAuth(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// decodeJSON unmarshals a response body into T, failing the test on error.
func decodeJSON[T any](t GinkgoTInterface, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
	return v
}
