package project_manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"go.uber.org/zap"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestProjectManager(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "ProjectManager Suite")
}

var testSig = &object.Signature{
	Name:  "strangsible-test",
	Email: "strangsible-test@example.com",
	When:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
}

const (
	mainStrangsible = `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory.ini
`
	featureStrangsible = `
playbooks:
  - name: feature
    playbook: feature.yml
    inventory: inventories/{{ .Branch }}-{{ .Environment }}.ini
`
)

// writeFixtureFile writes a file into the origin worktree.
func writeFixtureFile(t GinkgoTInterface, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// newOrigin builds a local origin repository with go-git:
//
//	main:    .strangsible.yml (playbook "site")
//	feature: .strangsible.yml (playbook "feature", templated inventory)
//	broken:  a .strangsible.yml without playbooks
//
// and returns the repository path and the branch heads. HEAD is left on
// main.
func newOrigin(t GinkgoTInterface) (string, map[string]string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin")
	repo, err := gogit.PlainInit(origin, false, gogit.WithDefaultBranch(plumbing.ReferenceName("refs/heads/main")))
	if err != nil {
		t.Fatalf("init origin: %v", err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}
	commit := func(msg string, files map[string]string) string {
		t.Helper()
		for name, content := range files {
			writeFixtureFile(t, origin, name, content)
		}
		for name := range files {
			if _, err := wt.Add(name); err != nil {
				t.Fatalf("add %s: %v", name, err)
			}
		}
		h, err := wt.Commit(msg, &gogit.CommitOptions{Author: testSig})
		if err != nil {
			t.Fatalf("commit %s: %v", msg, err)
		}
		return h.String()
	}

	mainHead := commit("main", map[string]string{
		".strangsible.yml": mainStrangsible,
		"site.yml":         "placeholder\n",
		"inventory.ini":    "placeholder\n",
		"feature.yml":      "placeholder\n",
	})
	if err := repo.Storer.SetReference(
		plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), plumbing.NewHash(mainHead))); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	if err := repo.Storer.SetReference(
		plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("feature"))); err != nil {
		t.Fatalf("switch HEAD to feature: %v", err)
	}
	featureHead := commit("feature", map[string]string{".strangsible.yml": featureStrangsible})
	if err := repo.Storer.SetReference(
		plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))); err != nil {
		t.Fatalf("switch HEAD back to main: %v", err)
	}
	if err := repo.Close(); err != nil {
		t.Fatalf("close origin: %v", err)
	}
	return origin, map[string]string{"main": mainHead, "feature": featureHead}
}

// newFixture builds the origin plus a Manager for a git-backed project "one"
// checked out next to the origin. It returns the manager, the origin path
// and the branch heads.
func newFixture(t GinkgoTInterface) (*Manager, string, map[string]string) {
	t.Helper()
	origin, revs := newOrigin(t)
	checkoutDir := filepath.Join(t.TempDir(), "checkout")
	projects := []cfg.ProjectConfig{{
		Name:       "one",
		Path:       checkoutDir,
		Git:        cfg.GitConfig{URL: origin, Branch: "main"},
		WorkingDir: checkoutDir,
		Vars:       map[string]string{"Environment": "prod"},
	}}
	m := New(projects, zap.NewNop(), nil)
	return m, origin, revs
}

var _ = Describe("New", func() {
	It("reports HasGit, sorted projects and lookups for git-backed projects", func() {
		m := New([]cfg.ProjectConfig{
			{Name: "b", Path: "/b"},
			{Name: "a", Path: "/a", Git: cfg.GitConfig{URL: "https://example.com/a.git"}},
		}, zap.NewNop(), nil)

		Expect(m.HasGit()).To(BeTrue())
		got := m.Projects()
		Expect(got).To(HaveLen(2))
		Expect(got[0].Name).To(Equal("a"))
		Expect(got[1].Name).To(Equal("b"))
		_, ok := m.Project("b")
		Expect(ok).To(BeTrue())
		_, ok = m.Project("nope")
		Expect(ok).To(BeFalse())
	})

	It("reports HasGit as false when no project has a git upstream", func() {
		plain := New([]cfg.ProjectConfig{{Name: "a", Path: "/a"}}, zap.NewNop(), nil)
		Expect(plain.HasGit()).To(BeFalse())
	})
})

var _ = Describe("InitialSync", func() {
	It("syncs the good projects even when one fails and reports the failing project", func() {
		m, origin, revs := newFixture(GinkgoT())
		// A second git project whose repository does not exist.
		extra := []cfg.ProjectConfig{
			{Name: "bad", Path: filepath.Join(GinkgoT().TempDir(), "checkout"), Git: cfg.GitConfig{URL: filepath.Join(GinkgoT().TempDir(), "missing.git"), Branch: "main"}, WorkingDir: GinkgoT().TempDir()},
		}
		m = New(append(m.Projects(), extra...), zap.NewNop(), nil)

		err := m.InitialSync(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("bad"))

		// The good project was loaded despite the other failing.
		tgt, ok := m.Project("one")
		Expect(ok).To(BeTrue())
		Expect(tgt.Playbooks).To(HaveLen(1))
		Expect(tgt.Playbooks[0].Name).To(Equal("site"))

		st, ok := m.GitStatus("one")
		Expect(ok).To(BeTrue())
		Expect(st.Rev).To(Equal(revs["main"]))
		Expect(st.Ref).To(Equal("main"))
		Expect(st.Cloned).To(BeTrue())
		Expect(st.URL).To(Equal(origin))
	})
})

var _ = Describe("Sync", func() {
	It("returns ErrUnknownTarget for an unknown project", func() {
		m, _, _ := newFixture(GinkgoT())
		plain := New(append(m.Projects(), cfg.ProjectConfig{Name: "local", Path: GinkgoT().TempDir()}), zap.NewNop(), nil)

		_, _, err := plain.Sync(context.Background(), "ghost", "")
		Expect(errors.Is(err, ErrUnknownTarget)).To(BeTrue())
	})

	It("returns ErrNotGit for a project without git", func() {
		m, _, _ := newFixture(GinkgoT())
		plain := New(append(m.Projects(), cfg.ProjectConfig{Name: "local", Path: GinkgoT().TempDir()}), zap.NewNop(), nil)

		_, _, err := plain.Sync(context.Background(), "local", "")
		Expect(errors.Is(err, ErrNotGit)).To(BeTrue())
	})

	It("switches to a new branch, reloads with templating and keeps the ref on re-sync", func() {
		m, _, revs := newFixture(GinkgoT())
		err := m.InitialSync(context.Background())
		Expect(err).ToNot(HaveOccurred())

		ctx := context.Background()
		rev, changed, err := m.Sync(ctx, "one", "feature")
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["feature"]))
		Expect(changed).To(BeTrue())

		tgt, _ := m.Project("one")
		Expect(tgt.Playbooks).To(HaveLen(1))
		Expect(tgt.Playbooks[0].Name).To(Equal("feature"))
		// The branch ref and the project's vars are substituted into the
		// templated inventory.
		Expect(tgt.Playbooks[0].Inventory).To(Equal("inventories/feature-prod.ini"))

		// A second sync without new commits reports no change, but the ref is
		// kept.
		rev, changed, err = m.Sync(ctx, "one", "")
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(rev).To(Equal(revs["feature"]))

		st, _ := m.GitStatus("one")
		Expect(st.Ref).To(Equal("feature"))
		Expect(st.Rev).To(Equal(revs["feature"]))
	})

	It("keeps the old playbooks when the .strangsible.yml reload fails after a sync", func() {
		m, origin, _ := newFixture(GinkgoT())
		err := m.InitialSync(context.Background())
		Expect(err).ToNot(HaveOccurred())

		// Add a "broken" branch upstream: a .strangsible.yml without playbooks.
		orepo, err := gogit.PlainOpen(origin)
		Expect(err).ToNot(HaveOccurred())
		mainRef, err := orepo.Reference(plumbing.ReferenceName("refs/heads/main"), true)
		Expect(err).ToNot(HaveOccurred())
		Expect(orepo.Storer.SetReference(
			plumbing.NewHashReference(plumbing.NewBranchReferenceName("broken"), mainRef.Hash()))).To(Succeed())
		Expect(orepo.Storer.SetReference(
			plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("broken")))).To(Succeed())
		wt, err := orepo.Worktree()
		Expect(err).ToNot(HaveOccurred())
		writeFixtureFile(GinkgoT(), origin, ".strangsible.yml", "working_dir: x\n")
		_, err = wt.Add(".strangsible.yml")
		Expect(err).ToNot(HaveOccurred())
		_, err = wt.Commit("broken", &gogit.CommitOptions{Author: testSig})
		Expect(err).ToNot(HaveOccurred())
		Expect(orepo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main")))).To(Succeed())
		orepo.Close()

		_, _, err = m.Sync(context.Background(), "one", "broken")
		Expect(err).To(HaveOccurred())

		tgt, _ := m.Project("one")
		Expect(tgt.Playbooks).To(HaveLen(1))
		Expect(tgt.Playbooks[0].Name).To(Equal("site"))
	})

	It("fails when the requested ref does not exist upstream", func() {
		m, _, _ := newFixture(GinkgoT())
		err := m.InitialSync(context.Background())
		Expect(err).ToNot(HaveOccurred())

		// A ref that does not exist upstream fails the sync.
		_, _, err = m.Sync(context.Background(), "one", "no-such-branch")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Reload", func() {
	It("re-reads the .strangsible.yml from the checkout", func() {
		m, _, _ := newFixture(GinkgoT())
		err := m.InitialSync(context.Background())
		Expect(err).ToNot(HaveOccurred())

		// Simulate the master having updated the checkout: the worker re-reads
		// the .strangsible.yml without touching git.
		alt := `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory.ini
  - name: extra
    playbook: extra.yml
    inventory: inventory.ini
`
		tgt, _ := m.Project("one")
		Expect(os.WriteFile(filepath.Join(tgt.Path, ".strangsible.yml"), []byte(alt), 0o644)).To(Succeed())
		err = m.Reload()
		Expect(err).ToNot(HaveOccurred())
		tgt, _ = m.Project("one")
		Expect(tgt.Playbooks).To(HaveLen(2))
		Expect(tgt.Playbooks[1].Name).To(Equal("extra"))
	})

	It("keeps the old playbooks when the .strangsible.yml fails to load", func() {
		m, _, _ := newFixture(GinkgoT())
		err := m.InitialSync(context.Background())
		Expect(err).ToNot(HaveOccurred())

		tgt, _ := m.Project("one")
		Expect(os.WriteFile(filepath.Join(tgt.Path, ".strangsible.yml"), []byte("working_dir: x\n"), 0o644)).To(Succeed())
		err = m.Reload()
		Expect(err).To(HaveOccurred())
		tgt, _ = m.Project("one")
		Expect(tgt.Playbooks).To(HaveLen(1))
		Expect(tgt.Playbooks[0].Name).To(Equal("site"))
	})
})
