package git

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	gossh "golang.org/x/crypto/ssh"
)

func TestGit(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Git Suite")
}

// --- Repo tests ------------------------------------------------------------

var testSig = &object.Signature{
	Name:  "strangsible-test",
	Email: "strangsible-test@example.com",
	When:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
}

func writeFixtureFile(t GinkgoTInterface, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		Fail(fmt.Sprintf("write %s: %v", name, err))
	}
}

// newOrigin builds a local origin repository with go-git:
//
//	main:    c1 -> c3
//	feature: c1 -> c2
//	tag v1.0 on c1
//
// and returns the repository path and the revisions of the three commits.
// HEAD is left on main at c3.
func newOrigin(t GinkgoTInterface) (string, map[string]string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin")
	repo, err := gogit.PlainInit(origin, false, gogit.WithDefaultBranch(plumbing.ReferenceName("refs/heads/main")))
	if err != nil {
		Fail(fmt.Sprintf("init origin: %v", err))
	}
	wt, err := repo.Worktree()
	if err != nil {
		Fail(fmt.Sprintf("worktree: %v", err))
	}
	commit := func(content, msg string) string {
		t.Helper()
		writeFixtureFile(t, origin, "file.txt", content)
		if _, err := wt.Add("file.txt"); err != nil {
			Fail(fmt.Sprintf("add: %v", err))
		}
		h, err := wt.Commit(msg, &gogit.CommitOptions{Author: testSig})
		if err != nil {
			Fail(fmt.Sprintf("commit %s: %v", msg, err))
		}
		return h.String()
	}
	setBranch := func(name string) {
		t.Helper()
		if err := repo.Storer.SetReference(
			plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName(name))); err != nil {
			Fail(fmt.Sprintf("set HEAD to %s: %v", name, err))
		}
	}

	c1 := commit("a\n", "c1")
	if err := repo.Storer.SetReference(
		plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), plumbing.NewHash(c1))); err != nil {
		Fail(fmt.Sprintf("create feature: %v", err))
	}
	setBranch("feature")
	c2 := commit("b\n", "c2")
	setBranch("main")
	c3 := commit("c\n", "c3")
	if _, err := repo.CreateTag("v1.0", plumbing.NewHash(c1), nil); err != nil {
		Fail(fmt.Sprintf("create tag: %v", err))
	}
	if err := repo.Close(); err != nil {
		Fail(fmt.Sprintf("close origin: %v", err))
	}
	return origin, map[string]string{"c1": c1, "c2": c2, "c3": c3}
}

// commitToOrigin appends a commit with the given file content to the current
// branch of an existing origin repository and returns its revision.
func commitToOrigin(t GinkgoTInterface, origin, content, msg string) string {
	t.Helper()
	repo, err := gogit.PlainOpen(origin)
	if err != nil {
		Fail(fmt.Sprintf("open origin: %v", err))
	}
	defer repo.Close()
	wt, err := repo.Worktree()
	if err != nil {
		Fail(fmt.Sprintf("worktree: %v", err))
	}
	writeFixtureFile(t, origin, "file.txt", content)
	if _, err := wt.Add("file.txt"); err != nil {
		Fail(fmt.Sprintf("add: %v", err))
	}
	h, err := wt.Commit(msg, &gogit.CommitOptions{Author: testSig})
	if err != nil {
		Fail(fmt.Sprintf("commit %s: %v", msg, err))
	}
	return h.String()
}

var _ = Describe("Repo.Sync", func() {
	It("clones the origin on first sync and tracks subsequent updates", func() {
		origin, revs := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "main", dir, "", zap.NewNop())

		Expect(repo.IsCloned()).To(BeFalse())

		ctx := context.Background()
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["c3"]))
		Expect(changed).To(BeTrue())
		Expect(repo.IsCloned()).To(BeTrue())
		branch, bRev, err := repo.Status(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(branch).To(Equal("main"))
		Expect(bRev).To(Equal(revs["c3"]))

		// No new commits: the revision is unchanged.
		rev, changed, err = repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(rev).To(Equal(revs["c3"]))

		// A new upstream commit is picked up.
		c4 := commitToOrigin(GinkgoT(), origin, "d\n", "c4")
		rev, changed, err = repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(c4))
		Expect(changed).To(BeTrue())

		// Local drift is reset away.
		writeFixtureFile(GinkgoT(), dir, "file.txt", "local drift\n")
		rev, changed, err = repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(rev).To(Equal(c4))
		content, err := os.ReadFile(filepath.Join(dir, "file.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(strings.TrimSpace(string(content))).To(Equal("d"))
	})

	It("switches to the ref set via SetRef", func() {
		origin, revs := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "main", dir, "", zap.NewNop())

		ctx := context.Background()
		_, _, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())

		repo.SetRef("feature")
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["c2"]))
		Expect(changed).To(BeTrue())
		Expect(repo.Ref()).To(Equal("feature"))
		branch, _, err := repo.Status(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(branch).To(Equal("feature"))
	})

	It("checks out a tag in detached state", func() {
		origin, revs := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "main", dir, "", zap.NewNop())

		ctx := context.Background()
		_, _, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())

		repo.SetRef("v1.0")
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["c1"]))
		Expect(changed).To(BeTrue())
		branch, _, err := repo.Status(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(branch).To(Equal("HEAD")) // detached
	})

	It("pins to a specific commit SHA", func() {
		origin, revs := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "", dir, "", zap.NewNop())

		ctx := context.Background()
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		// An empty ref tracks the default branch.
		Expect(rev).To(Equal(revs["c3"]))
		Expect(changed).To(BeTrue())
		branch, _, err := repo.Status(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(branch).To(Equal("main"))

		// Pin to a specific commit.
		repo.SetRef(revs["c2"])
		rev, changed, err = repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["c2"]))
		Expect(changed).To(BeTrue())
		branch, _, err = repo.Status(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(branch).To(Equal("HEAD")) // detached
	})

	It("tracks new commits on the remote default branch", func() {
		origin, _ := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "", dir, "", zap.NewNop())

		ctx := context.Background()
		_, _, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())

		// A new commit on the remote default branch is followed.
		c4 := commitToOrigin(GinkgoT(), origin, "d\n", "c4")
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(c4))
		Expect(changed).To(BeTrue())
	})

	It("fails when the origin is missing", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(filepath.Join(GinkgoT().TempDir(), "missing.git"), "main", dir, "", zap.NewNop())

		_, _, err := repo.Sync(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(repo.IsCloned()).To(BeFalse())
	})

	It("fails for an unknown ref", func() {
		origin, _ := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "no-such-branch", dir, "", zap.NewNop())

		_, _, err := repo.Sync(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("is not a branch, tag or commit"))
	})

	It("adopts a pre-existing non-empty directory instead of failing", func() {
		origin, revs := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		writeFixtureFile(GinkgoT(), dir, "leftover.txt", "old\n")
		writeFixtureFile(GinkgoT(), dir, "file.txt", "drift\n")
		repo := New(origin, "main", dir, "", zap.NewNop())

		rev, changed, err := repo.Sync(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(revs["c3"]))
		Expect(changed).To(BeTrue())
		Expect(repo.IsCloned()).To(BeTrue())

		// The tracked file matches the origin: drift in a path the remote
		// tracks is discarded, exactly like every later sync's force
		// checkout.
		data, err := os.ReadFile(filepath.Join(dir, "file.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("c\n"))
		// Untracked files are kept.
		data, err = os.ReadFile(filepath.Join(dir, "leftover.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(data)).To(Equal("old\n"))

		// The adoption is a one-off: the next sync sees a normal checkout.
		rev, changed, err = repo.Sync(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeFalse())
		Expect(rev).To(Equal(revs["c3"]))
	})

	It("does not leak the token in error messages", func() {
		const token = "super-secret-token-xyz"
		repo := New("https://127.0.0.1:9/x/y.git", "main", filepath.Join(GinkgoT().TempDir(), "work"), token, zap.NewNop())

		_, _, err := repo.Sync(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).ToNot(ContainSubstring(token))
	})
})

var _ = Describe("Repo.Status", func() {
	It("returns an error when the checkout is missing", func() {
		repo := New("unused", "main", GinkgoT().TempDir(), "", zap.NewNop())
		_, _, err := repo.Status(context.Background())
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Repo accessors", func() {
	It("expose the URL, dir and tracked ref", func() {
		repo := New("https://example.com/o/r.git", "main", "/tmp/work", "tok", zap.NewNop())
		Expect(repo.URL()).To(Equal("https://example.com/o/r.git"))
		Expect(repo.Dir()).To(Equal("/tmp/work"))
		Expect(repo.Ref()).To(Equal("main"))
		repo.SetRef("develop")
		Expect(repo.Ref()).To(Equal("develop"))
	})
})

var _ = Describe("clientOptions", func() {
	cases := []struct {
		name  string
		url   string
		token string
		ssh   bool
		want  int
	}{
		{"https with token", "https://github.com/o/r.git", "sekrit", false, 1},
		{"https without token", "https://github.com/o/r.git", "", false, 0},
		{"plain http with token", "http://github.com/o/r.git", "sekrit", false, 0},
		{"local path with token", "/tmp/origin", "sekrit", false, 0},
		{"https with ssh auth only", "https://github.com/o/r.git", "", true, 1},
		{"https with ssh auth and token", "https://github.com/o/r.git", "sekrit", true, 2},
	}
	for _, tc := range cases {
		It(tc.name, func() {
			r := New(tc.url, "", GinkgoT().TempDir(), tc.token, zap.NewNop())
			if tc.ssh {
				r.SetSSHAuth(NewSSHAuth("p", cfg.GitConfig{}, nil))
			}
			Expect(len(r.clientOptions())).To(Equal(tc.want))
		})
	}
})

var _ = Describe("redactError", func() {
	It("replaces the token with [REDACTED]", func() {
		r := New("u", "", "", "sekrit-token", zap.NewNop())
		err := r.redactError(errors.New("fatal: using sekrit-token"))
		Expect(err.Error()).To(ContainSubstring("[REDACTED]"))
		Expect(err.Error()).ToNot(ContainSubstring("sekrit-token"))
	})

	It("leaves the error unchanged without a token", func() {
		plain := New("u", "", "", "", zap.NewNop())
		err := plain.redactError(errors.New("fatal: plain"))
		Expect(err.Error()).To(ContainSubstring("plain"))
	})
})

// commitFile writes name in repoDir with the given content, stages it and
// commits it on the current branch, returning the new revision.
func commitFile(t GinkgoTInterface, repoDir, name, content, msg string) string {
	t.Helper()
	repo, err := gogit.PlainOpen(repoDir)
	if err != nil {
		Fail(fmt.Sprintf("open %s: %v", repoDir, err))
	}
	defer repo.Close()
	wt, err := repo.Worktree()
	if err != nil {
		Fail(fmt.Sprintf("worktree: %v", err))
	}
	writeFixtureFile(t, repoDir, name, content)
	if _, err := wt.Add(name); err != nil {
		Fail(fmt.Sprintf("add %s: %v", name, err))
	}
	h, err := wt.Commit(msg, &gogit.CommitOptions{Author: testSig})
	if err != nil {
		Fail(fmt.Sprintf("commit %s: %v", msg, err))
	}
	return h.String()
}

// newSubmoduleSuper builds two local repositories: a submodule repository
// with one commit on main, and a superproject on main that records that
// commit as a gitlink at path "sub" through a .gitmodules file. It returns
// the superproject and submodule paths, the recorded submodule revision and
// the superproject HEAD revision.
func newSubmoduleSuper(t GinkgoTInterface) (super, sub, subRev, superRev string) {
	t.Helper()
	tmp := t.TempDir()

	sub = filepath.Join(tmp, "sub")
	subRepo, err := gogit.PlainInit(sub, false, gogit.WithDefaultBranch(plumbing.ReferenceName("refs/heads/main")))
	if err != nil {
		Fail(fmt.Sprintf("init sub: %v", err))
	}
	subWt, err := subRepo.Worktree()
	if err != nil {
		Fail(fmt.Sprintf("sub worktree: %v", err))
	}
	writeFixtureFile(t, sub, "file.txt", "sub1\n")
	if _, err := subWt.Add("file.txt"); err != nil {
		Fail(fmt.Sprintf("add: %v", err))
	}
	subHash, err := subWt.Commit("sub1", &gogit.CommitOptions{Author: testSig})
	if err != nil {
		Fail(fmt.Sprintf("commit sub1: %v", err))
	}
	if err := subRepo.Close(); err != nil {
		Fail(fmt.Sprintf("close sub: %v", err))
	}

	super = filepath.Join(tmp, "super")
	superRepo, err := gogit.PlainInit(super, false, gogit.WithDefaultBranch(plumbing.ReferenceName("refs/heads/main")))
	if err != nil {
		Fail(fmt.Sprintf("init super: %v", err))
	}
	wt, err := superRepo.Worktree()
	if err != nil {
		Fail(fmt.Sprintf("super worktree: %v", err))
	}
	writeFixtureFile(t, super, ".gitmodules",
		"[submodule \"sub\"]\n\tpath = sub\n\turl = "+sub+"\n")
	if _, err := wt.Add(".gitmodules"); err != nil {
		Fail(fmt.Sprintf("add .gitmodules: %v", err))
	}
	if _, err := wt.Commit("add .gitmodules", &gogit.CommitOptions{Author: testSig}); err != nil {
		Fail(fmt.Sprintf("commit .gitmodules: %v", err))
	}
	setGitlink(t, superRepo, "sub", subHash.String())
	h, err := wt.Commit("add submodule", &gogit.CommitOptions{Author: testSig})
	if err != nil {
		Fail(fmt.Sprintf("commit submodule: %v", err))
	}
	if err := superRepo.Close(); err != nil {
		Fail(fmt.Sprintf("close super: %v", err))
	}
	return super, sub, subHash.String(), h.String()
}

// setGitlink stages (or replaces) the gitlink entry of path name in the
// repository's index, pinning it to the given revision.
func setGitlink(t GinkgoTInterface, repo *gogit.Repository, name, rev string) {
	t.Helper()
	idx, err := repo.Storer.Index()
	if err != nil {
		Fail(fmt.Sprintf("index: %v", err))
	}
	h := plumbing.NewHash(rev)
	for i, e := range idx.Entries {
		if e.Name == name && e.Mode == filemode.Submodule {
			idx.Entries[i].Hash = h
			if err := repo.Storer.SetIndex(idx); err != nil {
				Fail(fmt.Sprintf("set index: %v", err))
			}
			return
		}
	}
	idx.Entries = append(idx.Entries, &index.Entry{
		Name: name,
		Mode: filemode.Submodule,
		Hash: h,
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		Fail(fmt.Sprintf("set index: %v", err))
	}
}

var _ = Describe("Repo.Sync with submodules", func() {
	It("clones and checks out the submodule on first sync", func() {
		super, _, _, superRev := newSubmoduleSuper(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(super, "main", dir, "", zap.NewNop())
		repo.SetSubmodulesSync(true)

		ctx := context.Background()
		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(rev).To(Equal(superRev))
		Expect(changed).To(BeTrue())

		content, err := os.ReadFile(filepath.Join(dir, "sub", "file.txt"))
		Expect(err).ToNot(HaveOccurred(), "submodule should be checked out")
		Expect(strings.TrimSpace(string(content))).To(Equal("sub1"))
	})

	It("updates the submodule when the superproject records a new revision", func() {
		super, sub, _, _ := newSubmoduleSuper(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(super, "main", dir, "", zap.NewNop())
		repo.SetSubmodulesSync(true)

		ctx := context.Background()
		_, _, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())

		// A new commit in the submodule, recorded by the superproject.
		subRev := commitFile(GinkgoT(), sub, "file.txt", "sub2\n", "sub2")
		superRepo, err := gogit.PlainOpen(super)
		Expect(err).ToNot(HaveOccurred())
		setGitlink(GinkgoT(), superRepo, "sub", subRev)
		wt, err := superRepo.Worktree()
		Expect(err).ToNot(HaveOccurred())
		_, err = wt.Commit("bump submodule", &gogit.CommitOptions{Author: testSig})
		Expect(err).ToNot(HaveOccurred())
		Expect(superRepo.Close()).To(Succeed())

		rev, changed, err := repo.Sync(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeTrue())

		content, err := os.ReadFile(filepath.Join(dir, "sub", "file.txt"))
		Expect(err).ToNot(HaveOccurred(), "submodule should be updated")
		Expect(strings.TrimSpace(string(content))).To(Equal("sub2"))
		Expect(rev).ToNot(BeEmpty())
	})

	It("leaves submodules untouched while synchronization is disabled", func() {
		super, _, _, _ := newSubmoduleSuper(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(super, "main", dir, "", zap.NewNop())

		rev, changed, err := repo.Sync(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeTrue())
		Expect(rev).ToNot(BeEmpty())

		_, err = os.Stat(filepath.Join(dir, "sub", "file.txt"))
		Expect(err).To(HaveOccurred(), "submodule should not be checked out")
	})

	It("leaves checkouts without submodules untouched", func() {
		origin, _ := newOrigin(GinkgoT())
		dir := filepath.Join(GinkgoT().TempDir(), "work")
		repo := New(origin, "main", dir, "", zap.NewNop())

		_, changed, err := repo.Sync(context.Background())
		Expect(err).ToNot(HaveOccurred())
		Expect(changed).To(BeTrue())
	})
})

// Dir is the directory holding the checkout.
func (r *Repo) Dir() string { return r.dir }

// Ref is the tracked ref.
func (r *Repo) Ref() string { return r.ref }

// Status reports the checkout's current branch (or "HEAD" when detached)
// and its HEAD revision.
func (r *Repo) Status(_ context.Context) (branch, rev string, err error) {
	repo, err := r.open()
	if err != nil {
		return "", "", err
	}
	defer repo.Close() //nolint:errcheck // best-effort cleanup of the repository handle

	rev, err = headRev(repo)
	if err != nil {
		return "", "", err
	}
	branch = "HEAD"
	if head, herr := repo.Storer.Reference(plumbing.HEAD); herr == nil && head.Type() == plumbing.SymbolicReference && head.Target().IsBranch() {
		branch = head.Target().Short()
	}
	return branch, rev, nil
}

// --- SSHAuth tests ---------------------------------------------------------

// fakeKeyStore is an in-memory KeyStore: it serves a fixed project ID and
// key pool, and records the host keys the callback saves.
type fakeKeyStore struct {
	id       uint64
	keys     []store.SSHKeyRecord
	hostKeys []store.HostKeyRecord

	projectErr error
	listErr    error

	saved []store.HostKeyRecord
}

func (f *fakeKeyStore) ProjectID(_ context.Context, _ string) (uint64, error) {
	if f.projectErr != nil {
		return 0, f.projectErr
	}
	return f.id, nil
}

func (f *fakeKeyStore) ListSSHKeys(_ context.Context, _ uint64) ([]store.SSHKeyRecord, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.keys, nil
}

func (f *fakeKeyStore) ListHostKeys(_ context.Context, _ uint64) ([]store.HostKeyRecord, error) {
	return f.hostKeys, nil
}

func (f *fakeKeyStore) SaveHostKey(_ context.Context, key store.HostKeyRecord) error {
	f.saved = append(f.saved, key)
	return nil
}

// newTestKey returns a fresh ed25519 private key PEM, the public key itself,
// and its authorized-keys representation.
func newTestKey(t GinkgoTInterface) (string, gossh.PublicKey, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	Expect(err).ToNot(HaveOccurred())
	pub, err := gossh.NewPublicKey(priv.Public())
	Expect(err).ToNot(HaveOccurred())
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		pub, string(gossh.MarshalAuthorizedKey(pub))
}

// newEncryptedPEM returns a passphrase-protected EC private key in the
// classic encrypted PEM form that ParsePrivateKeyWithPassphrase decrypts.
func newEncryptedPEM(t GinkgoTInterface, passphrase string) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	der, err := x509.MarshalECPrivateKey(priv)
	Expect(err).ToNot(HaveOccurred())
	block, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", der, []byte(passphrase), x509.PEMCipherAES256)
	Expect(err).ToNot(HaveOccurred())
	return string(pem.EncodeToMemory(block))
}

func sshRequest(t GinkgoTInterface, raw string) *transport.Request {
	t.Helper()
	u, err := url.Parse(raw)
	Expect(err).ToNot(HaveOccurred())
	return &transport.Request{URL: u}
}

var _ = Describe("SSHAuth", func() {
	const (
		project = "acme/site"
		keyName = "deploy"
		host    = "git.example.com"
	)

	var (
		keys       *fakeKeyStore
		privPEM    string
		pub        gossh.PublicKey
		pubAllowed string
	)

	BeforeEach(func() {
		privPEM, pub, pubAllowed = newTestKey(GinkgoT())
		keys = &fakeKeyStore{id: 7}
		keys.keys = []store.SSHKeyRecord{{Name: keyName, PrivateKey: privPEM}}
	})

	config := func(g cfg.GitConfig) *gossh.ClientConfig {
		t := GinkgoT()
		auth := NewSSHAuth(project, g, keys)
		cc, err := auth.ClientConfig(context.Background(), sshRequest(t, "ssh://"+host+"/acme.git"))
		Expect(err).ToNot(HaveOccurred())
		return cc
	}

	It("fails without a key store", func() {
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, nil)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("requires the database store")))
	})

	It("fails when git.ssh_key is unset", func() {
		auth := NewSSHAuth(project, cfg.GitConfig{}, keys)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("git.ssh_key is not set")))
	})

	It("fails when the named key is not in the pool", func() {
		keys.keys = []store.SSHKeyRecord{{Name: "other", PrivateKey: privPEM}}
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("not one of the project's stored keys")))
	})

	It("fails when the project cannot be resolved", func() {
		keys.projectErr = errors.New("no such project")
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("resolve project")))
	})

	It("fails when the key pool cannot be listed", func() {
		keys.listErr = errors.New("database is down")
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("list stored ssh keys")))
	})

	It("authenticates with the stored key and defaults the user to git", func() {
		cc := config(cfg.GitConfig{SSHKey: keyName})
		Expect(cc.User).To(Equal("git"))
		Expect(cc.Auth).To(HaveLen(1))
		Expect(cc.HostKeyCallback).ToNot(BeNil())
		// go-git's SSH transport loads a known_hosts database whenever
		// HostKeyAlgorithms is empty, so the list must always be set.
		Expect(cc.HostKeyAlgorithms).ToNot(BeEmpty())
	})

	It("uses the user from the URL when present", func() {
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys)
		cc, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://deploy@"+host+"/acme.git"))
		Expect(err).ToNot(HaveOccurred())
		Expect(cc.User).To(Equal("deploy"))
	})

	It("decrypts a passphrase-protected stored key", func() {
		keys.keys = []store.SSHKeyRecord{{
			Name:       keyName,
			PrivateKey: newEncryptedPEM(GinkgoT(), "hunter2"),
			Passphrase: "hunter2",
		}}
		cc, err := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys).
			ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).ToNot(HaveOccurred())
		Expect(cc.Auth).To(HaveLen(1))

		keys.keys[0].Passphrase = "wrong"
		_, err = NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys).
			ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("stored key")))
	})

	It("reads the key pool on every call", func() {
		keys.keys = nil
		auth := NewSSHAuth(project, cfg.GitConfig{SSHKey: keyName}, keys)
		req := sshRequest(GinkgoT(), "ssh://"+host+"/acme.git")
		_, err := auth.ClientConfig(context.Background(), req)
		Expect(err).To(MatchError(ContainSubstring("not one of the project's stored keys")))

		keys.keys = append(keys.keys, store.SSHKeyRecord{Name: keyName, PrivateKey: privPEM})
		cc, err := auth.ClientConfig(context.Background(), req)
		Expect(err).ToNot(HaveOccurred())
		Expect(cc.Auth).To(HaveLen(1))
	})

	It("queues an unknown host key for approval under the api policy", func() {
		// No policy set: the default (api) applies.
		cc := config(cfg.GitConfig{SSHKey: keyName})
		err := cc.HostKeyCallback(host+":22", nil, pub)
		Expect(err).To(MatchError(ContainSubstring("pending approval")))
		Expect(keys.saved).To(HaveLen(1))
		Expect(keys.saved[0].Host).To(Equal(host)) // port stripped
		Expect(keys.saved[0].Fingerprint).To(Equal(gossh.FingerprintSHA256(pub)))
		Expect(keys.saved[0].PublicKey).To(Equal(pubAllowed))
		Expect(keys.saved[0].Status).To(Equal(store.HostKeyPending))

		// Once approved over the API the same key verifies.
		keys.hostKeys = []store.HostKeyRecord{{
			ProjectID:   keys.id,
			Host:        host,
			Fingerprint: gossh.FingerprintSHA256(pub),
			PublicKey:   pubAllowed,
			Status:      store.HostKeyApproved,
		}}
		Expect(cc.HostKeyCallback(host+":22", nil, pub)).To(Succeed())

		// A different key for the host is a change: rejected and recorded.
		_, otherPub, _ := newTestKey(GinkgoT())
		err = cc.HostKeyCallback(host, nil, otherPub)
		Expect(err).To(MatchError(ContainSubstring("changed")))
		Expect(keys.saved).To(HaveLen(2))
		Expect(keys.saved[1].Status).To(Equal(store.HostKeyRejected))
	})

	It("verifies against the known_hosts file under the known_hosts policy", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "known_hosts")
		Expect(os.WriteFile(path, []byte(host+" "+pubAllowed), 0o600)).To(Succeed())

		cc := config(cfg.GitConfig{
			SSHKey:         keyName,
			HostKeyPolicy:  cfg.PolicyKnownHosts,
			KnownHostsFile: path,
		})
		remote := &net.TCPAddr{IP: net.ParseIP("20.113.44.2"), Port: 22}
		Expect(cc.HostKeyCallback(host+":22", remote, pub)).To(Succeed())

		_, otherPub, _ := newTestKey(GinkgoT())
		Expect(cc.HostKeyCallback(host, remote, otherPub)).ToNot(Succeed())
	})

	It("fails when the known_hosts file cannot be read", func() {
		auth := NewSSHAuth(project, cfg.GitConfig{
			SSHKey:         keyName,
			HostKeyPolicy:  cfg.PolicyKnownHosts,
			KnownHostsFile: filepath.Join(GinkgoT().TempDir(), "missing"),
		}, keys)
		_, err := auth.ClientConfig(context.Background(), sshRequest(GinkgoT(), "ssh://"+host+"/acme.git"))
		Expect(err).To(MatchError(ContainSubstring("host key store")))
	})
})
