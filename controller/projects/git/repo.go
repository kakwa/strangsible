// Package git manages a local checkout of a remote repository, cloning on first
// use and keeping it pinned to a tracked ref; built on go-git, no git binary needed.
package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	gitclient "github.com/go-git/go-git/v6/plumbing/client"
	githttp "github.com/go-git/go-git/v6/plumbing/transport/http"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// remoteName is the name the remote is registered as inside the checkout.
const remoteName = "origin"

// Repo is a local checkout of a remote repository, pinned to a tracked ref.
type Repo struct {
	url            string
	ref            string
	dir            string
	token          string
	sshAuth        gitclient.SSHAuth
	submodulesSync bool
	logger         *zap.SugaredLogger
}

// New returns a Repo for the given remote. dir is the checkout directory; ref
// is the tracked branch, tag or commit; token is an optional https credential.
func New(u, ref, dir, token string, logger *zap.Logger) *Repo {
	return &Repo{url: u, ref: ref, dir: dir, token: token, logger: logging.Sugar(logger)}
}

// SetSSHAuth attaches SSH authentication for every ssh:// request: the
// superproject when it is an SSH remote, and any submodule that uses one.
func (r *Repo) SetSSHAuth(auth gitclient.SSHAuth) { r.sshAuth = auth }

// URL is the remote repository URL, without credentials.
func (r *Repo) URL() string { return r.url }

// SetRef changes the tracked ref, e.g. when a sync request switches the
// project to another branch.
func (r *Repo) SetRef(ref string) { r.ref = ref }

// SetSubmodulesSync enables or disables git submodule synchronization (off by
// default): with it on, every sync updates submodules to recorded revisions.
func (r *Repo) SetSubmodulesSync(on bool) { r.submodulesSync = on }

// IsCloned reports whether dir holds a git checkout.
func (r *Repo) IsCloned() bool {
	_, err := os.Stat(filepath.Join(r.dir, ".git"))
	return err == nil
}

// Sync clones (first sync) or updates to the tracked ref; an empty ref tracks the
// default branch. Returns the new HEAD revision and whether the revision changed.
func (r *Repo) Sync(ctx context.Context) (string, bool, error) {
	repo, oldRev, hadOld, err := r.openOrClone(ctx)
	if err != nil {
		return "", false, err
	}
	defer repo.Close() //nolint:errcheck // best-effort cleanup of the repository handle

	if r.ref != "" {
		err = r.checkoutRef(ctx, repo)
	} else {
		// No tracked ref: follow the remote's default branch.
		err = r.trackDefaultBranch(ctx, repo)
	}
	if err != nil {
		return "", false, err
	}

	if err := r.syncSubmodules(ctx, repo); err != nil {
		return "", false, err
	}

	rev, err := headRev(repo)
	if err != nil {
		return "", false, err
	}
	changed := !hadOld || rev != oldRev
	r.logger.Infow("git synced",
		"url", r.url, "ref", r.ref, "rev", rev, "changed", changed)
	return rev, changed, nil
}

// openOrClone opens the checkout if it exists, cloning otherwise; a directory
// that exists but holds no checkout is adopted (see cloneOrAdopt).
func (r *Repo) openOrClone(ctx context.Context) (*git.Repository, string, bool, error) {
	if !r.IsCloned() {
		repo, err := r.cloneOrAdopt(ctx)
		if err != nil {
			return nil, "", false, err
		}
		return repo, "", false, nil
	}
	repo, err := r.open()
	if err != nil {
		return nil, "", false, err
	}
	oldRev, hadOld := "", false
	if rev, err := headRev(repo); err == nil {
		oldRev, hadOld = rev, true
	}
	return repo, oldRev, hadOld, nil
}

// cloneOrAdopt clones the remote into r.dir when missing or empty, or adopts it in
// place (git init + origin) when it already holds files, so leftovers recover.
func (r *Repo) cloneOrAdopt(ctx context.Context) (*git.Repository, error) {
	if entries, err := os.ReadDir(r.dir); err == nil && len(entries) > 0 {
		repo, err := git.PlainInit(r.dir, false)
		if err != nil {
			return nil, r.redactError(fmt.Errorf("git init: %w", err))
		}
		if _, err := repo.CreateRemote(&config.RemoteConfig{
			Name: remoteName,
			URLs: []string{r.url},
		}); err != nil {
			_ = repo.Close() //nolint:errcheck // best-effort cleanup of the repository handle
			return nil, r.redactError(fmt.Errorf("register remote %q: %w", remoteName, err))
		}
		r.logger.Warnw("project directory was not empty; adopting it as the checkout",
			"url", r.url, "dir", r.dir)
		return repo, nil
	}
	return r.clone(ctx)
}

// clone clones the remote into r.dir, which must not exist or be empty. All
// branches and tags are fetched so any tracked ref resolves later.
func (r *Repo) clone(ctx context.Context) (*git.Repository, error) {
	repo, err := git.PlainCloneContext(ctx, r.dir, &git.CloneOptions{
		URL:           r.url,
		RemoteName:    remoteName,
		Tags:          plumbing.AllTags,
		ClientOptions: r.clientOptions(),
	})
	if err != nil {
		return nil, r.redactError(fmt.Errorf("git clone: %w", err))
	}
	return repo, nil
}

// open opens the checkout in r.dir.
func (r *Repo) open() (*git.Repository, error) {
	repo, err := git.PlainOpen(r.dir)
	if err != nil {
		return nil, r.redactError(fmt.Errorf("open repository: %w", err))
	}
	return repo, nil
}

// listRemoteRefs lists the remote's refs via ls-remote.
func (r *Repo) listRemoteRefs(ctx context.Context, repo *git.Repository) ([]*plumbing.Reference, error) {
	remote, err := repo.Remote(remoteName)
	if err != nil {
		return nil, err
	}
	refs, err := remote.ListContext(ctx, &git.ListOptions{ClientOptions: r.clientOptions()})
	if err != nil {
		return nil, r.redactError(fmt.Errorf("git ls-remote: %w", err))
	}
	return refs, nil
}

// checkoutRef moves the checkout onto the tracked ref: a remote branch is
// pinned to a local branch of the same name; a tag or commit detaches.
func (r *Repo) checkoutRef(ctx context.Context, repo *git.Repository) error {
	refs, err := r.listRemoteRefs(ctx, repo)
	if err != nil {
		return err
	}

	var hash plumbing.Hash
	var branch string
	switch {
	case refIn(refs, "refs/heads/"+r.ref):
		hash, err = r.fetchBranch(ctx, repo, r.ref)
		if err != nil {
			return err
		}
		branch = r.ref
	case refIn(refs, "refs/tags/"+r.ref):
		if err := r.fetch(ctx, repo, "+refs/tags/"+r.ref+":refs/tags/"+r.ref); err != nil {
			return err
		}
		ref, err := repo.Reference(plumbing.ReferenceName("refs/tags/"+r.ref), true)
		if err != nil {
			return fmt.Errorf("resolve tag %s: %w", r.ref, err)
		}
		hash = ref.Hash()
	default:
		// A commit: resolve it against the local object store, fetching all
		// remote refs first if the commit is not there yet.
		h, err := repo.ResolveRevision(plumbing.Revision(r.ref))
		if err != nil {
			if ferr := r.fetchAll(ctx, repo); ferr != nil {
				return ferr
			}
			if h, err = repo.ResolveRevision(plumbing.Revision(r.ref)); err != nil {
				return fmt.Errorf("ref %q is not a branch, tag or commit", r.ref)
			}
		}
		hash = *h
	}

	if branch != "" {
		return r.checkoutBranch(repo, branch, hash)
	}
	return r.checkoutDetached(repo, hash)
}

// trackDefaultBranch follows the remote's default branch (from its HEAD
// advertisement) and keeps a local branch of the same name pinned to it.
func (r *Repo) trackDefaultBranch(ctx context.Context, repo *git.Repository) error {
	refs, err := r.listRemoteRefs(ctx, repo)
	if err != nil {
		return err
	}
	var name string
	for _, ref := range refs {
		if ref.Name() == plumbing.HEAD {
			name = strings.TrimPrefix(ref.Target().String(), "refs/heads/")
			break
		}
	}
	if name == "" {
		return nil // no usable remote HEAD; leave the checkout where it is
	}
	hash, err := r.fetchBranch(ctx, repo, name)
	if err != nil {
		return err
	}
	return r.checkoutBranch(repo, name, hash)
}

// fetchBranch fetches the remote branch name into its origin/name tracking
// ref and resolves it.
func (r *Repo) fetchBranch(ctx context.Context, repo *git.Repository, name string) (plumbing.Hash, error) {
	if err := r.fetch(ctx, repo, "+refs/heads/"+name+":refs/remotes/origin/"+name); err != nil {
		return plumbing.Hash{}, err
	}
	ref, err := repo.Reference(plumbing.ReferenceName("refs/remotes/origin/"+name), true)
	if err != nil {
		return plumbing.Hash{}, fmt.Errorf("resolve origin/%s: %w", name, err)
	}
	return ref.Hash(), nil
}

// syncSubmodules initializes and updates every submodule to the revision recorded
// in the checkout, recursing into nested submodules with the same credentials.
func (r *Repo) syncSubmodules(ctx context.Context, repo *git.Repository) error {
	if !r.submodulesSync {
		return nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	subs, err := wt.Submodules()
	if err != nil {
		return r.redactError(fmt.Errorf("list submodules: %w", err))
	}
	if len(subs) == 0 {
		return nil
	}
	if err := subs.UpdateContext(ctx, &git.SubmoduleUpdateOptions{
		Init:              true,
		RecurseSubmodules: git.DefaultSubmoduleRecursionDepth,
		ClientOptions:     r.clientOptions(),
	}); err != nil {
		return r.redactError(fmt.Errorf("git submodule update: %w", err))
	}
	r.logger.Infow("git submodules synced", "url", r.url, "count", len(subs))
	return nil
}

// checkoutBranch pins the local branch name to the given commit and checks
// it out, the equivalent of `git checkout -B name origin/name`.
func (r *Repo) checkoutBranch(repo *git.Repository, name string, h plumbing.Hash) error {
	local := plumbing.NewBranchReferenceName(name)
	if err := repo.Storer.SetReference(plumbing.NewHashReference(local, h)); err != nil {
		return fmt.Errorf("set branch ref: %w", err)
	}
	return r.checkout(repo, &git.CheckoutOptions{Branch: local, Force: true})
}

// checkoutDetached checks out the given commit without a branch, the
// equivalent of `git checkout --detach <rev>`.
func (r *Repo) checkoutDetached(repo *git.Repository, h plumbing.Hash) error {
	return r.checkout(repo, &git.CheckoutOptions{Hash: h, Force: true})
}

// checkout force-checks-out opts, discarding any local drift so the working
// tree matches the project exactly.
func (r *Repo) checkout(repo *git.Repository, opts *git.CheckoutOptions) error {
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	if err := wt.Checkout(opts); err != nil {
		return fmt.Errorf("git checkout: %w", err)
	}
	return nil
}

// fetch fetches one refspec from the remote. "Already up to date" is a
// successful outcome, not an error.
func (r *Repo) fetch(ctx context.Context, repo *git.Repository, refspec string) error {
	return r.fetchSpecs(ctx, repo, []config.RefSpec{config.RefSpec(refspec)})
}

// fetchAll refreshes all remote branches and tags.
func (r *Repo) fetchAll(ctx context.Context, repo *git.Repository) error {
	return r.fetchSpecs(ctx, repo, []config.RefSpec{
		config.RefSpec("+refs/heads/*:refs/remotes/origin/*"),
		config.RefSpec("+refs/tags/*:refs/tags/*"),
	})
}

func (r *Repo) fetchSpecs(ctx context.Context, repo *git.Repository, specs []config.RefSpec) error {
	err := repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName:    remoteName,
		RefSpecs:      specs,
		Force:         true,
		ClientOptions: r.clientOptions(),
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return r.redactError(fmt.Errorf("git fetch: %w", err))
	}
	return nil
}

func refIn(refs []*plumbing.Reference, name string) bool {
	for _, ref := range refs {
		if ref.Name().String() == name {
			return true
		}
	}
	return false
}

func headRev(repo *git.Repository) (string, error) {
	head, err := repo.Reference(plumbing.HEAD, true)
	if err != nil {
		return "", fmt.Errorf("resolve HEAD: %w", err)
	}
	return head.Hash().String(), nil
}

// clientOptions returns the go-git client options: SSH auth covers every ssh://
// request, including submodules of an https superproject; token is HTTP basic auth.
func (r *Repo) clientOptions() []gitclient.Option {
	var opts []gitclient.Option
	if r.sshAuth != nil {
		opts = append(opts, gitclient.WithSSHAuth(r.sshAuth))
	}
	if r.token != "" && strings.HasPrefix(r.url, "https://") {
		opts = append(opts,
			gitclient.WithHTTPAuth(&githttp.BasicAuth{Username: r.token, Password: ""}))
	}
	return opts
}

// redactError removes the credential from an error message before it reaches
// logs or API responses.
func (r *Repo) redactError(err error) error {
	if r.token == "" {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), r.token, "[REDACTED]"))
}
