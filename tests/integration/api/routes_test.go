package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/controller/projects"
	"github.com/kakwa/strangsible/controller/ssh"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

// testTargets is the configuration used by most route tests: one project with
// two playbooks.
var testTargets = []cfg.ProjectConfig{{
	Name: "home",
	Playbooks: []cfg.PlaybookConfig{
		{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
		{Name: "other", Playbook: "other.yml", Inventory: "inventory.ini"},
	},
}}

// fakeSyncer is a canned Syncer for the project hook tests.
type fakeSyncer struct {
	projects []cfg.ProjectConfig
	called   int
	lastTgt  string
	lastBr   string
	rev      string
	changed  bool
	syncErr  error
	lastSync map[string]time.Time
}

func (f *fakeSyncer) Sync(_ context.Context, project, branch string) (string, bool, error) {
	f.called++
	f.lastTgt = project
	f.lastBr = branch
	if f.syncErr == nil {
		if f.lastSync == nil {
			f.lastSync = map[string]time.Time{}
		}
		f.lastSync[project] = time.Now()
	}
	return f.rev, f.changed, f.syncErr
}

func (f *fakeSyncer) Projects() []cfg.ProjectConfig { return f.projects }

func (f *fakeSyncer) LastSync(project string) (time.Time, bool) {
	ts, ok := f.lastSync[project]
	return ts, ok
}

func newSyncTestServer(t GinkgoTInterface, syncer projects.Syncer) (*api.Server, *playbook.Applier) {
	t.Helper()
	st := testutil.OpenDB(t, "server")
	apr := playbook.New(testTargets, stubExecutor{}, st, zap.NewNop())
	s := api.New(&cfg.ServerConfig{AuthDisable: true},
		&controller.Controller{Applier: apr, Store: st, Syncer: syncer}, nil, zap.NewNop())
	return s, apr
}

func postHook(t GinkgoTInterface, s *api.Server, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, s, path, body, headers)
}

const homeHook = "/api/v1/projects/home/hook"

var _ = Describe("Project Hook Success", func() {
	It("reports the sync result and refreshes the applier playbooks", func() {
		// The syncer reports a refreshed playbook list for the project.
		refreshed := []cfg.ProjectConfig{{
			Name: "home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
				{Name: "newjob", Playbook: "newjob.yml", Inventory: "inventory.ini"},
			},
		}}
		fake := &fakeSyncer{projects: refreshed, rev: "abc123", changed: true}
		s, apr := newSyncTestServer(GinkgoT(), fake)

		proj, ok := apr.Project("home")
		Expect(ok).To(BeTrue())
		Expect(proj.Playbooks).To(HaveLen(2))
		Expect(proj.Playbooks[1].Name).To(Equal("other"))

		rec := postHook(GinkgoT(), s, homeHook, `{"branch":"develop"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var out struct {
			Project string `json:"project"`
			Rev     string `json:"rev"`
			Changed bool   `json:"changed"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&out)).To(Succeed())
		Expect(out.Project).To(Equal("home"))
		Expect(out.Rev).To(Equal("abc123"))
		Expect(out.Changed).To(BeTrue())
		Expect(fake.called).To(Equal(1))
		Expect(fake.lastTgt).To(Equal("home"))
		Expect(fake.lastBr).To(Equal("develop"))
		proj, ok = apr.Project("home")
		Expect(ok).To(BeTrue())
		Expect(proj.Playbooks).To(HaveLen(2))
		Expect(proj.Playbooks[1].Name).To(Equal("newjob"))
	})
})

var _ = Describe("Project Detail Git Fields", func() {
	It("reports git and last_sync once a hook synced a git-backed project", func() {
		fake := &fakeSyncer{projects: []cfg.ProjectConfig{{
			Name: "home",
			Git:  cfg.GitConfig{URL: "https://example.com/home.git"},
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
			},
		}}, rev: "abc123", changed: true}
		s, _ := newSyncTestServer(GinkgoT(), fake)

		rec := postHook(GinkgoT(), s, homeHook, `{}`, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())

		rec = doGet(GinkgoT(), s, "/api/v1/projects/home")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var out struct {
			Name     string     `json:"name"`
			Git      bool       `json:"git"`
			LastSync *time.Time `json:"last_sync"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&out)).To(Succeed())
		Expect(out.Name).To(Equal("home"))
		Expect(out.Git).To(BeTrue())
		Expect(out.LastSync).ToNot(BeNil())
	})

	It("omits last_sync for a project that never synced", func() {
		s, _ := newSyncTestServer(GinkgoT(), &fakeSyncer{projects: testTargets})
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var out struct {
			Git      bool       `json:"git"`
			LastSync *time.Time `json:"last_sync"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&out)).To(Succeed())
		Expect(out.Git).To(BeFalse())
		Expect(out.LastSync).To(BeNil())
	})
})

var _ = Describe("Project Hook Errors", func() {
	var s *api.Server
	errs := &fakeSyncer{syncErr: fmt.Errorf("%w: %q", projects.ErrUnknownTarget, "ghost")}

	BeforeEach(func() {
		s, _ = newSyncTestServer(GinkgoT(), errs)
	})

	for _, tc := range []struct {
		name string
		path string
		body string
		code int
	}{
		{"unknown project", "/api/v1/projects/nope/hook", `{}`, http.StatusNotFound},
		{"malformed body", homeHook, `{`, http.StatusBadRequest},
		{"unknown project", homeHook, `{}`, http.StatusNotFound},
	} {
		It("answers "+tc.name+" with "+fmt.Sprint(tc.code), func() {
			Expect(postHook(GinkgoT(), s, tc.path, tc.body, nil).Code).To(Equal(tc.code))
		})
	}

	It("answers 400 when the project is not a git repo", func() {
		errs.syncErr = fmt.Errorf("%w: %q", projects.ErrNotGit, "local")
		Expect(postHook(GinkgoT(), s, homeHook, `{}`, nil).Code).To(Equal(http.StatusBadRequest))
	})

	It("answers 502 on an unexpected git failure", func() {
		errs.syncErr = errors.New("git clone: connection refused")
		Expect(postHook(GinkgoT(), s, homeHook, `{}`, nil).Code).To(Equal(http.StatusBadGateway))
	})

	It("answers 404 when no syncer is configured", func() {
		none, _ := newSyncTestServer(GinkgoT(), nil)
		Expect(postHook(GinkgoT(), none, homeHook, `{}`, nil).Code).To(Equal(http.StatusNotFound))
	})
})

func newSSHServerWithStore(t GinkgoTInterface, st *store.DB) *api.Server {
	t.Helper()
	apr := playbook.New(testTargets, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

// hostKeysPath is the project-scoped list of keys awaiting a decision.
func hostKeysPath() string {
	return "/api/v1/projects/home/hostkeys"
}

// hostKeyPath is the project-scoped target of the approve/reject patch.
func hostKeyPath(host string) string {
	return "/api/v1/projects/home/hosts/" + host
}

var _ = Describe("Host Keys Without Pending Keys", func() {
	It("lists no keys and answers 404 for a host with no pending key", func() {
		// The project row still exists, as it does after a server start.
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "hostkeynossh")
		Expect(st.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home",
		}})).To(Succeed())
		s := newSSHServerWithStore(GinkgoT(), st)

		rec := doGet(GinkgoT(), s, hostKeysPath())
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		keys, _ := decodeList[ssh.HostKey](GinkgoT(), rec.Body.Bytes())
		Expect(keys).To(BeEmpty())

		patch := `[{"op":"replace","path":"/status","value":"approved"}]`
		Expect(patchJSON(GinkgoT(), s, hostKeyPath("web1"), patch, nil).Code).To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Host Key Approval Via New API", func() {
	It("lists pending keys, approves with a fingerprint guard, and rejects", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "hostkeys")
		Expect(st.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home",
		}})).To(Succeed())
		projectID, err := st.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		for _, key := range []store.HostKeyRecord{
			{ProjectID: projectID, Host: "10.0.0.9", Fingerprint: "SHA256:abc", PublicKey: "ssh-ed25519 AAAA", Status: store.HostKeyPending, FirstSeen: time.Now().UTC()},
			{ProjectID: projectID, Host: "10.0.0.10", Fingerprint: "SHA256:def", PublicKey: "ssh-ed25519 BBBB", Status: store.HostKeyPending, FirstSeen: time.Now().UTC()},
		} {
			Expect(st.SaveHostKey(ctx, key)).To(Succeed())
		}
		s := newSSHServerWithStore(GinkgoT(), st)

		// The list is project-scoped: every key awaiting a decision, in host
		// order ("10.0.0.10" sorts before "10.0.0.9" as a string).
		rec := doGet(GinkgoT(), s, hostKeysPath())
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		keys, _ := decodeList[ssh.HostKey](GinkgoT(), rec.Body.Bytes())
		Expect(keys).To(HaveLen(2))
		Expect(keys[0].Host).To(Equal("10.0.0.10"))
		Expect(keys[0].Fingerprint).To(Equal("SHA256:def"))
		Expect(keys[1].Host).To(Equal("10.0.0.9"))
		Expect(keys[1].Fingerprint).To(Equal("SHA256:abc"))

		// A wrong fingerprint is a conflict, not an approval.
		wrong := `[{"op":"replace","path":"/status","value":"approved"},{"op":"replace","path":"/fingerprint","value":"SHA256:wrong"}]`
		Expect(patchJSON(GinkgoT(), s, hostKeyPath("10.0.0.9"), wrong, nil).Code).To(Equal(http.StatusConflict))
		keys, _ = decodeList[ssh.HostKey](GinkgoT(), doGet(GinkgoT(), s, hostKeysPath()).Body.Bytes())
		Expect(keys).To(HaveLen(2), "key must still be pending after a failed approval: %+v", keys)

		// Approval is a JSON Patch on /status, with an optional fingerprint guard.
		approve := `[{"op":"replace","path":"/status","value":"approved"},{"op":"replace","path":"/fingerprint","value":"SHA256:abc"}]`
		rec = patchJSON(GinkgoT(), s, hostKeyPath("10.0.0.9"), approve, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		var out struct {
			Status string `json:"status"`
			Host   string `json:"host"`
		}
		Expect(json.NewDecoder(rec.Body).Decode(&out)).To(Succeed())
		Expect(out.Status).To(Equal("approved"))
		Expect(out.Host).To(Equal("10.0.0.9"))
		keys, _ = decodeList[ssh.HostKey](GinkgoT(), doGet(GinkgoT(), s, hostKeysPath()).Body.Bytes())
		Expect(keys).To(ConsistOf(HaveField("Host", "10.0.0.10")), "approved key is still listed: %+v", keys)
		Expect(patchJSON(GinkgoT(), s, hostKeyPath("10.0.0.9"), approve, nil).Code).To(Equal(http.StatusNotFound))

		// Rejection needs only the /status operation.
		reject := `[{"op":"replace","path":"/status","value":"rejected"}]`
		rec = patchJSON(GinkgoT(), s, hostKeyPath("10.0.0.10"), reject, nil)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		keys, _ = decodeList[ssh.HostKey](GinkgoT(), doGet(GinkgoT(), s, hostKeysPath()).Body.Bytes())
		Expect(keys).To(BeEmpty(), "rejected key is still listed: %+v", keys)
	})
})

var _ = Describe("Host Key Patch Validation", func() {
	var s *api.Server

	BeforeEach(func() {
		st := testutil.OpenDB(GinkgoT(), "hostkeypatch")
		s = newSSHServerWithStore(GinkgoT(), st)
	})

	for _, body := range []string{
		`not json`,
		`[{"op":"remove","path":"/status"}]`,
		`[{"op":"replace","path":"/other","value":"approved"}]`,
		`[{"op":"replace","path":"/status","value":"maybe"}]`,
		`[]`,
	} {
		It("rejects the patch body "+body, func() {
			Expect(patchJSON(GinkgoT(), s, hostKeyPath("web1"), body, nil).Code).To(Equal(http.StatusBadRequest))
		})
	}

	It("answers 404 for an unknown project on patch and list", func() {
		unknown := struct{ patch, list string }{
			patch: "/api/v1/projects/nope/hosts/web1",
			list:  "/api/v1/projects/nope/hostkeys",
		}
		Expect(patchJSON(GinkgoT(), s, unknown.patch, `[{"op":"replace","path":"/status","value":"approved"}]`, nil).Code).
			To(Equal(http.StatusNotFound))
		Expect(doGet(GinkgoT(), s, unknown.list).Code).To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("SPA Fallback", func() {
	var s *api.Server

	BeforeEach(func() {
		s = newTestServer(GinkgoT())
	})

	// / and any client-side route fall back to the embedded index.html.
	for _, path := range []string{"/", "/runs/42", "/hosts/web1"} {
		It("serves index.html for "+path, func() {
			rec := doGet(GinkgoT(), s, path)
			Expect(rec.Code).To(Equal(http.StatusOK), "path %s", path)
			Expect(rec.Header().Get("Content-Type")).To(Equal("text/html; charset=utf-8"), "path %s", path)
		})
	}
})

var _ = Describe("ListenAndServe", func() {
	It("returns when the context is cancelled", func() {
		st := testutil.OpenDB(GinkgoT(), "server")
		s := api.New(&cfg.ServerConfig{ListenAddr: "127.0.0.1:0", AuthDisable: true},
			&controller.Controller{
				Applier: playbook.New(testTargets, stubExecutor{}, st, zap.NewNop()),
				Store:   st,
			}, nil, zap.NewNop())

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() { errCh <- s.ListenAndServe(ctx) }()

		time.Sleep(200 * time.Millisecond)
		cancel()
		// Receive(Equal(nil)) would never match: the channel carries a typed
		// nil error, and DeepEqual treats that as unequal to an untyped nil.
		// BeNil understands interface kinds.
		Eventually(errCh, "10s", "200ms").To(Receive(BeNil()))
	})
})
