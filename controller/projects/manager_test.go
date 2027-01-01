package projects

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
	"github.com/kakwa/strangsible/model"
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
	m := New(projects, zap.NewNop(), nil, nil)
	return m, origin, revs
}

var _ = Describe("New", func() {
	It("reports HasGit, sorted projects and lookups for git-backed projects", func() {
		m := New([]cfg.ProjectConfig{
			{Name: "b", Path: "/b"},
			{Name: "a", Path: "/a", Git: cfg.GitConfig{URL: "https://example.com/a.git"}},
		}, zap.NewNop(), nil, nil)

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
		plain := New([]cfg.ProjectConfig{{Name: "a", Path: "/a"}}, zap.NewNop(), nil, nil)
		Expect(plain.HasGit()).To(BeFalse())
	})
})

var _ = Describe("Sync", func() {
	It("clones the project, loads its playbooks and reports its status", func() {
		m, origin, revs := newFixture(GinkgoT())

		rev, changed, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["main"]))
		Expect(changed).To(BeTrue())

		tgt, ok := m.Project("one")
		Expect(ok).To(BeTrue())
		Expect(tgt.Playbooks).To(HaveLen(1))
		Expect(tgt.Playbooks[0].Name).To(Equal("site"))

		st, ok := m.gitStatus("one")
		Expect(ok).To(BeTrue())
		Expect(st.Rev).To(Equal(revs["main"]))
		Expect(st.Ref).To(Equal("main"))
		Expect(st.Cloned).To(BeTrue())
		Expect(st.URL).To(Equal(origin))
	})

	It("records the last sync timestamp only after a successful sync", func() {
		m, _, _ := newFixture(GinkgoT())

		_, ok := m.LastSync("one")
		Expect(ok).To(BeFalse())
		_, ok = m.LastSync("ghost")
		Expect(ok).To(BeFalse())

		_, _, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())
		ts, ok := m.LastSync("one")
		Expect(ok).To(BeTrue())
		Expect(ts).To(BeTemporally("~", time.Now(), time.Minute))
	})

	It("returns ErrUnknownTarget for an unknown project", func() {
		m, _, _ := newFixture(GinkgoT())
		plain := New(append(m.Projects(), cfg.ProjectConfig{Name: "local", Path: GinkgoT().TempDir()}), zap.NewNop(), nil, nil)

		_, _, err := plain.Sync(context.Background(), "ghost", "")
		Expect(errors.Is(err, ErrUnknownTarget)).To(BeTrue())
	})

	It("returns ErrNotGit for a project without git", func() {
		m, _, _ := newFixture(GinkgoT())
		plain := New(append(m.Projects(), cfg.ProjectConfig{Name: "local", Path: GinkgoT().TempDir()}), zap.NewNop(), nil, nil)

		_, _, err := plain.Sync(context.Background(), "local", "")
		Expect(errors.Is(err, ErrNotGit)).To(BeTrue())
	})

	It("switches to a new branch, reloads with templating and keeps the ref on re-sync", func() {
		m, _, revs := newFixture(GinkgoT())
		_, _, err := m.Sync(context.Background(), "one", "")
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

		st, _ := m.gitStatus("one")
		Expect(st.Ref).To(Equal("feature"))
		Expect(st.Rev).To(Equal(revs["feature"]))
	})

	It("keeps the old playbooks when the .strangsible.yml reload fails after a sync", func() {
		m, origin, _ := newFixture(GinkgoT())
		_, _, err := m.Sync(context.Background(), "one", "")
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
		_, _, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())

		// A ref that does not exist upstream fails the sync.
		_, _, err = m.Sync(context.Background(), "one", "no-such-branch")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Reload", func() {
	It("re-reads the .strangsible.yml from the checkout", func() {
		m, _, _ := newFixture(GinkgoT())
		_, _, err := m.Sync(context.Background(), "one", "")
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
		_, _, err := m.Sync(context.Background(), "one", "")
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

// fakeSecretsStore is an in-memory SecretsStore resolving every name to the same row with a fixed record list.
type fakeSecretsStore struct {
	notFound bool
	records  []store.SecretRecord
}

func (f *fakeSecretsStore) ProjectID(context.Context, string) (uint64, error) {
	if f.notFound {
		return 0, store.ErrNotFound
	}
	return 7, nil
}

func (f *fakeSecretsStore) ListSecrets(context.Context, uint64) ([]store.SecretRecord, error) {
	return f.records, nil
}

// newSecretFixture builds the git fixture with a Manager given the SecretsStore (nil for no store).
func newSecretFixture(t GinkgoTInterface, st SecretsStore) *Manager {
	t.Helper()
	origin, _ := newOrigin(t)
	checkoutDir := filepath.Join(t.TempDir(), "checkout")
	projects := []cfg.ProjectConfig{{
		Name:       "one",
		Path:       checkoutDir,
		Git:        cfg.GitConfig{URL: origin, Branch: "main"},
		WorkingDir: checkoutDir,
		Vars:       map[string]string{"Environment": "prod"},
	}}
	return New(projects, zap.NewNop(), nil, st)
}

// writeTemplatedConfig replaces the checkout's .strangsible.yml so the next load renders the given body.
func writeTemplatedConfig(t GinkgoTInterface, m *Manager, body string) {
	t.Helper()
	tgt, ok := m.Project("one")
	Expect(ok).To(BeTrue())
	Expect(os.WriteFile(filepath.Join(tgt.Path, ".strangsible.yml"), []byte(body), 0o644)).To(Succeed())
}

var _ = Describe("Secret templating", func() {
	It("renders the stored secrets of the project and picks up rotations on reload", func() {
		st := &fakeSecretsStore{records: []store.SecretRecord{
			{Name: "db", Values: []string{"old", "current"}},
			{Name: "empty"},
		}}
		m := newSecretFixture(GinkgoT(), st)
		_, _, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())

		writeTemplatedConfig(GinkgoT(), m, `
playbooks:
  - name: site
    playbook: "site-{{ .Secrets.db }}.yml"
    inventory: "{{ .Secrets.empty }}.ini"
`)
		Expect(m.Reload()).To(Succeed())
		tgt, _ := m.Project("one")
		Expect(tgt.Playbooks).To(HaveLen(1))
		// The last value is the current one; an empty list renders as "".
		Expect(tgt.Playbooks[0].Playbook).To(Equal("site-current.yml"))
		Expect(tgt.Playbooks[0].Inventory).To(Equal(".ini"))

		// Rotation appends a value; the next reload renders the new last one.
		st.records[0].Values = append(st.records[0].Values, "newer")
		Expect(m.Reload()).To(Succeed())
		tgt, _ = m.Project("one")
		Expect(tgt.Playbooks[0].Playbook).To(Equal("site-newer.yml"))
	})

	It("renders without secrets while the project row does not exist yet", func() {
		st := &fakeSecretsStore{notFound: true}
		m := newSecretFixture(GinkgoT(), st)
		_, _, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())

		writeTemplatedConfig(GinkgoT(), m, `
playbooks:
  - name: site
    playbook: "site-{{ .Secrets.db }}.yml"
    inventory: inventory.ini
`)
		// A missing secret is a load error; the previous config is kept.
		Expect(m.Reload()).To(HaveOccurred())
		tgt, _ := m.Project("one")
		Expect(tgt.Playbooks[0].Playbook).To(Equal("site.yml"))

		// Once the row exists, the next reload renders the secret.
		st.notFound = false
		st.records = []store.SecretRecord{{Name: "db", Values: []string{"v1"}}}
		Expect(m.Reload()).To(Succeed())
		tgt, _ = m.Project("one")
		Expect(tgt.Playbooks[0].Playbook).To(Equal("site-v1.yml"))
	})

	It("renders without secrets when the manager has no store", func() {
		m := newSecretFixture(GinkgoT(), nil)
		_, _, err := m.Sync(context.Background(), "one", "")
		Expect(err).ToNot(HaveOccurred())

		// A config without secret references loads fine.
		writeTemplatedConfig(GinkgoT(), m, `
playbooks:
  - name: site
    playbook: site.yml
    inventory: inventory.ini
`)
		Expect(m.Reload()).To(Succeed())

		// A secret reference fails when the manager has no store.
		writeTemplatedConfig(GinkgoT(), m, `
playbooks:
  - name: site
    playbook: "site-{{ .Secrets.db }}.yml"
    inventory: inventory.ini
`)
		Expect(m.Reload()).To(HaveOccurred())
		tgt, _ := m.Project("one")
		Expect(tgt.Playbooks[0].Playbook).To(Equal("site.yml"))
	})
})

// GitStatus reports the checkout state of a git-backed project. It is
// test-only: production code never reads git status.
type GitStatus struct {
	URL    string `json:"url"`
	Ref    string `json:"ref"`
	Rev    string `json:"rev,omitempty"`
	Cloned bool   `json:"cloned"`
}

func (m *Manager) gitStatus(name string) (GitStatus, bool) {
	m.mu.RLock()
	repo, ok := m.repos[name]
	var st GitStatus
	if ok {
		st = GitStatus{URL: repo.URL(), Ref: m.refs[name]}
	}
	m.mu.RUnlock()
	if !ok {
		return GitStatus{}, false
	}
	st.Cloned = repo.IsCloned()
	if st.Cloned {
		if r, err := gogit.PlainOpen(m.projects[name].Path); err == nil {
			defer r.Close()
			if head, err := r.Head(); err == nil {
				st.Rev = head.Hash().String()
			}
		}
	}
	return st, true
}
