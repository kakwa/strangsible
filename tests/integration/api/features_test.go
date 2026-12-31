package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

var _ = Describe("New features API", func() {
	It("prevents editing or deleting config-managed SSH keys and secrets", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "from_config_api")
		GinkgoT().Cleanup(func() { _ = st.Close() })

		projs := []cfg.ProjectConfig{{
			Name:      "cfgproj",
			Playbooks: []cfg.PlaybookConfig{{Name: "site", Inventory: "inv.ini"}},
			SSHKeys:   []cfg.SSHKeySpec{{Name: "cfg-key", PrivateKey: testKeyPEM()}},
		}}
		Expect(st.SyncProjects(ctx, projs)).To(Succeed())
		pid, err := st.ProjectID(ctx, "cfgproj")
		Expect(err).NotTo(HaveOccurred())
		Expect(st.AddSecret(ctx, store.SecretRecord{
			ProjectID: pid, Name: "cfg-sec", Values: []string{"v1"}, FromConfig: true,
		})).To(Succeed())

		apr := playbook.New(projs, stubExecutor{}, st, zap.NewNop())
		s := api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())

		// SSH key list reports from_config=true and DELETE returns 403.
		rec := doGet(GinkgoT(), s, "/api/v1/projects/cfgproj/ssh-keys")
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Body.String()).To(ContainSubstring(`"from_config":true`))

		req := httptest.NewRequest(http.MethodDelete, "/api/v1/projects/cfgproj/ssh-keys/cfg-key", nil)
		rec = httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusForbidden))

		// Secret PUT and DELETE return 403.
		req = httptest.NewRequest(http.MethodPut, "/api/v1/projects/cfgproj/secrets/cfg-sec", strings.NewReader(`{"values":["v2"]}`))
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusForbidden))

		req = httptest.NewRequest(http.MethodDelete, "/api/v1/projects/cfgproj/secrets/cfg-sec", nil)
		rec = httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusForbidden))
	})

	It("returns playbook and host task changes with task name filtering", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "changes_api")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		Expect(st.SyncProjects(ctx, testProjects)).To(Succeed())

		run := &store.RunRecord{Project: "home", Playbook: "site", State: store.RunStateRunning}
		Expect(st.CreateRun(ctx, run)).To(Succeed())
		now := time.Now().UTC().Truncate(time.Second)
		_, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Install Nginx", Status: "changed", Diff: "+nginx", FinishedAt: now,
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web2", Task: "Reload Systemd", Status: "changed", Diff: "+reload", FinishedAt: now.Add(time.Second),
		})
		Expect(err).NotTo(HaveOccurred())

		apr := playbook.New(testProjects, stubExecutor{}, st, zap.NewNop())
		s := api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks/site/changes")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var page struct {
			Data []store.TaskRunRecord `json:"data"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &page)).To(Succeed())
		Expect(page.Data).To(HaveLen(2))

		rec = doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks/site/changes?task=nginx")
		Expect(rec.Code).To(Equal(http.StatusOK))
		page.Data = nil
		Expect(json.Unmarshal(rec.Body.Bytes(), &page)).To(Succeed())
		Expect(page.Data).To(HaveLen(1))
		Expect(page.Data[0].Task).To(Equal("Install Nginx"))

		rec = doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks/site/hosts/web1/changes")
		Expect(rec.Code).To(Equal(http.StatusOK))
		page.Data = nil
		Expect(json.Unmarshal(rec.Body.Bytes(), &page)).To(Succeed())
		Expect(page.Data).To(HaveLen(1))
		Expect(page.Data[0].Host).To(Equal("web1"))
	})

	It("lists recorded webhook events for a project", func() {
		ctx := context.Background()
		st := testutil.OpenDB(GinkgoT(), "webhooks_api")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		Expect(st.SyncProjects(ctx, testProjects)).To(Succeed())

		pid, err := st.ProjectID(ctx, "home")
		Expect(err).NotTo(HaveOccurred())
		Expect(st.RecordWebhookEvent(ctx, store.WebhookEventRecord{
			ProjectID: pid, Branch: "main", Rev: "deadbeef", Changed: true, Status: "ok",
		})).To(Succeed())

		apr := playbook.New(testProjects, stubExecutor{}, st, zap.NewNop())
		s := api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/hook/events")
		Expect(rec.Code).To(Equal(http.StatusOK))
		var page struct {
			Data []store.WebhookEventRecord `json:"data"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &page)).To(Succeed())
		Expect(page.Data).To(HaveLen(1))
		Expect(page.Data[0].Rev).To(Equal("deadbeef"))
	})
})
