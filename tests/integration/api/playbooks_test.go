package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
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

func newPlaybookFileServer(t GinkgoTInterface, dir string) *api.Server {
	t.Helper()
	projects := []cfg.ProjectConfig{{
		Name: "home",
		Path: dir,
		Playbooks: []cfg.PlaybookConfig{{
			Name:        "site",
			Playbook:    "site.yml",
			Inventory:   "inventory.ini",
			WorkingDir:  dir,
			ProjectPath: dir,
		}},
	}}
	st := testutil.OpenDB(t, "playbook-files")
	apr := ansible_playbook_wrapper.NewAnsible(projects, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
}

var _ = Describe("Playbook Host Counts", func() {
	It("reports host and failed-host counts per playbook", func() {
		st := testutil.OpenDB(GinkgoT(), "playbook-host-counts")
		finished := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		syncTestProjects(GinkgoT(), st)
		Expect(st.SaveRun(context.Background(), store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "site", StartedAt: finished.Add(-time.Minute),
				FinishedAt: finished, Success: false, Hosts: 5, FailedHosts: 2,
			},
		})).To(Succeed())
		s := newProjectServer(st)

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		pbs, _ := decodeList[playbookInfo](GinkgoT(), rec.Body.Bytes())
		byName := map[string]playbookInfo{}
		for _, pb := range pbs {
			byName[pb.Name] = pb
		}
		Expect(byName["site"].Hosts).To(Equal(5))
		Expect(byName["site"].FailedHosts).To(Equal(2))
		Expect(byName["other"].Hosts).To(BeZero())
		Expect(byName["other"].FailedHosts).To(BeZero())
	})
})

// Describe("Playbook Unreachable Status") pins the status the playbooks list
// reports for a run whose hosts ansible could not reach at all: it is
// "unreachable", not "failed", and the unreachable count is exposed so the
// UI can show "0 of N hosts reachable" instead of a green OK badge.
var _ = Describe("Playbook Unreachable Status", func() {
	It("reports all-unreachable runs as unreachable and mixed runs as failed", func() {
		st := testutil.OpenDB(GinkgoT(), "playbook-unreachable-status")
		finished := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
		runs := []store.RunRecord{
			// Every host unreachable: the whole run failed before any task ran.
			{Project: "home", Playbook: "site", StartedAt: finished.Add(-time.Minute),
				FinishedAt: finished, ExitCode: 4, Success: false,
				Hosts: 1, FailedHosts: 0, UnreachableHosts: 1},
			// Mixed outcome: some hosts failed, some unreachable. The run is
			// "failed"; the unreachable count is still reported.
			{Project: "home", Playbook: "other", StartedAt: finished.Add(-2 * time.Minute),
				FinishedAt: finished, ExitCode: 4, Success: false,
				Hosts: 3, FailedHosts: 1, UnreachableHosts: 1},
		}
		syncTestProjects(GinkgoT(), st)
		for _, r := range runs {
			Expect(st.SaveRun(context.Background(), store.RunInput{Run: r})).To(Succeed())
		}
		s := newProjectServer(st)

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		pbs, _ := decodeList[playbookInfo](GinkgoT(), rec.Body.Bytes())
		byName := map[string]playbookInfo{}
		for _, pb := range pbs {
			byName[pb.Name] = pb
		}
		Expect(byName["site"].LastStatus).To(Equal("unreachable"))
		Expect(byName["site"].UnreachableHosts).To(Equal(1))
		Expect(byName["site"].FailedHosts).To(BeZero())
		Expect(byName["other"].LastStatus).To(Equal("failed"))
		Expect(byName["other"].UnreachableHosts).To(Equal(1))
		Expect(byName["other"].FailedHosts).To(Equal(1))
	})
})

var _ = Describe("Playbook File Endpoint", func() {
	var s *api.Server
	var dir string

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "site.yml"), []byte("- name: Configure site\n"), 0o600)).
			To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "inventory.ini"), []byte("[web]\nweb-01\n"), 0o600)).
			To(Succeed())
		s = newPlaybookFileServer(GinkgoT(), dir)
	})

	const base = "/api/v1/projects/home/playbooks/site/files/"
	for _, tc := range []struct {
		name, path, wantContent string
	}{
		{name: "playbook", path: "playbook", wantContent: "- name: Configure site\n"},
		{name: "inventory", path: "inventory", wantContent: "[web]\nweb-01\n"},
	} {
		It("serves the "+tc.name+" file with its content", func() {
			rec := doGet(GinkgoT(), s, base+tc.path)
			Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
			var got struct {
				Playbook string `json:"playbook"`
				Kind     string `json:"kind"`
				Path     string `json:"path"`
				Content  string `json:"content"`
			}
			Expect(json.Unmarshal(rec.Body.Bytes(), &got)).To(Succeed())
			Expect(got.Playbook).To(Equal("site"))
			Expect(got.Kind).To(Equal(tc.path))
			Expect(got.Path).To(Equal(map[string]string{
				"playbook": "site.yml", "inventory": "inventory.ini",
			}[tc.path]))
			Expect(got.Content).To(Equal(tc.wantContent))
		})
	}

	It("rejects an unknown kind", func() {
		Expect(doGet(GinkgoT(), s, base+"secrets").Code).To(Equal(http.StatusBadRequest))
	})

	It("answers 404 for an unknown playbook", func() {
		Expect(doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks/ghost/files/playbook").Code).
			To(Equal(http.StatusNotFound))
	})

	It("answers 404 when the file is missing", func() {
		Expect(os.Remove(filepath.Join(dir, "site.yml"))).To(Succeed())
		Expect(doGet(GinkgoT(), s, base+"playbook").Code).To(Equal(http.StatusNotFound))
	})
})

// Containment is checked again when the file is opened, so a bad config or a
// symlink swapped in after config load cannot escape the checkout. These specs
// do not need a database, unlike the suite above.
var _ = Describe("Playbook File Containment", func() {
	var dir string
	const base = "/api/v1/projects/home/playbooks/site/files/inventory"

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "site.yml"), []byte("- name: site\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "inventory.ini"), []byte("[web]\nweb-01\n"), 0o600)).To(Succeed())
	})

	serverFor := func(inventory string) *api.Server {
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: dir,
			Playbooks: []cfg.PlaybookConfig{{
				Name: "site", Playbook: "site.yml", Inventory: inventory,
				WorkingDir: dir, ProjectPath: dir,
			}},
		}}
		apr := ansible_playbook_wrapper.NewAnsible(projects, stubExecutor{}, nil, zap.NewNop())
		return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr}, nil, zap.NewNop())
	}

	It("refuses an inventory path outside the checkout", func() {
		Expect(os.WriteFile(filepath.Join(filepath.Dir(dir), "outside.ini"), []byte("OUTSIDE\n"), 0o600)).To(Succeed())
		DeferCleanup(func() { _ = os.Remove(filepath.Join(filepath.Dir(dir), "outside.ini")) })

		rec := doGet(GinkgoT(), serverFor("../outside.ini"), base)
		Expect(rec.Code).NotTo(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).NotTo(ContainSubstring("OUTSIDE"))
	})

	It("refuses an absolute inventory path outside the checkout", func() {
		outside := filepath.Join(filepath.Dir(dir), "absolute.ini")
		Expect(os.WriteFile(outside, []byte("OUTSIDE\n"), 0o600)).To(Succeed())
		DeferCleanup(func() { _ = os.Remove(outside) })

		rec := doGet(GinkgoT(), serverFor(outside), base)
		Expect(rec.Code).NotTo(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).NotTo(ContainSubstring("OUTSIDE"))
	})

	It("refuses a symlinked inventory that escapes the checkout", func() {
		outside := filepath.Join(filepath.Dir(dir), "outside-linked.ini")
		Expect(os.WriteFile(outside, []byte("OUTSIDE\n"), 0o600)).To(Succeed())
		DeferCleanup(func() { _ = os.Remove(outside) })
		Expect(os.Symlink(outside, filepath.Join(dir, "linked.ini"))).To(Succeed())

		rec := doGet(GinkgoT(), serverFor("linked.ini"), base)
		Expect(rec.Code).NotTo(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).NotTo(ContainSubstring("OUTSIDE"))
	})

	It("still serves a symlink that stays inside the checkout", func() {
		Expect(os.Symlink("inventory.ini", filepath.Join(dir, "linked-inside.ini"))).To(Succeed())
		rec := doGet(GinkgoT(), serverFor("linked-inside.ini"), base)
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		Expect(rec.Body.String()).To(ContainSubstring("[web]"))
	})
})
