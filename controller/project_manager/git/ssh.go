package git

import (
	"context"
	"fmt"
	"time"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ssh"
	store "github.com/kakwa/strangsible/model"
	gossh "golang.org/x/crypto/ssh"
)

// defaultHostKeyAlgorithms is the host key algorithm preference list used for
// git server connections: ed25519 first (the key type operators pin from
// provider documentation, e.g. GitHub's published fingerprints), then the
// ECDSA and RSA variants for servers that do not offer ed25519. The list must
// be set explicitly: go-git's SSH transport loads a known_hosts database
// whenever HostKeyAlgorithms is empty — even when a HostKeyCallback is set —
// to derive per-host algorithms, and strangsible manages host keys through its
// own store and never reads known_hosts files.
var defaultHostKeyAlgorithms = []string{
	gossh.KeyAlgoED25519,
	gossh.KeyAlgoECDSA256,
	gossh.KeyAlgoRSASHA256,
	gossh.KeyAlgoRSA,
}

// KeyStore is the part of the database store SSH git authentication needs:
// the project's client key pool and its host key decisions. *store.DB (and
// therefore the full store.Store interface) implements it; the narrow type
// keeps the git package independent of unrelated store methods.
type KeyStore interface {
	ssh.HostKeyDB
	// ListSSHKeys returns the private keys stored for one project, in name
	// order.
	ListSSHKeys(ctx context.Context, projectID uint64) ([]store.SSHKeyRecord, error)
}

// SSHAuth builds the go-git SSH client configuration for one project's git
// remote. The client key is read from the project's stored key pool on every
// connection, so keys added or rotated through the API take effect without a
// restart and no key material is written to disk. The server's host key is
// verified through the shared HostKeyStore machinery, so git server trust
// decisions go through the same pending/approve flow as host trust
// decisions.
type SSHAuth struct {
	project    string
	keyName    string
	policy     cfg.HostKeyPolicy
	knownHosts string
	caFiles    []string
	keys       KeyStore
}

// NewSSHAuth returns the SSH authentication for a project's git remote. The
// host key policy defaults to api; the file-based policies use the git
// block's resolved paths. keys may be nil, in which case building a client
// configuration fails with a clear error rather than silently falling back
// to the SSH agent or a known_hosts file.
func NewSSHAuth(project string, g cfg.GitConfig, keys KeyStore) *SSHAuth {
	policy := g.HostKeyPolicy
	if policy == "" {
		policy = cfg.PolicyAPI
	}
	return &SSHAuth{
		project:    project,
		keyName:    g.SSHKey,
		policy:     policy,
		knownHosts: g.KnownHostsFile,
		caFiles:    g.CAFiles,
		keys:       keys,
	}
}

// ClientConfig implements gitclient.SSHAuth: it returns an ssh.ClientConfig
// authenticating with the project's stored key (named by git.ssh_key) and
// verifying the git server's host key per the project's policy. Supplying it
// keeps go-git's SSH transport from falling back to the agent or a
// known_hosts file.
func (a *SSHAuth) ClientConfig(ctx context.Context, req *transport.Request) (*gossh.ClientConfig, error) {
	if a.keys == nil {
		return nil, fmt.Errorf("project %q: git SSH authentication requires the database store", a.project)
	}
	if a.keyName == "" {
		return nil, fmt.Errorf("project %q: git URL uses SSH but git.ssh_key is not set", a.project)
	}

	user := "git"
	if req.URL.User != nil {
		if u := req.URL.User.Username(); u != "" {
			user = u
		}
	}

	dbCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	id, err := a.keys.ProjectID(dbCtx, a.project)
	if err != nil {
		return nil, fmt.Errorf("resolve project %q: %w", a.project, err)
	}
	stored, err := a.keys.ListSSHKeys(dbCtx, id)
	if err != nil {
		return nil, fmt.Errorf("list stored ssh keys: %w", err)
	}
	var signer gossh.Signer
	for _, k := range stored {
		if k.Name != a.keyName {
			continue
		}
		if k.Passphrase != "" {
			signer, err = gossh.ParsePrivateKeyWithPassphrase([]byte(k.PrivateKey), []byte(k.Passphrase))
		} else {
			signer, err = gossh.ParsePrivateKey([]byte(k.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("stored key %q: %w", k.Name, err)
		}
		break
	}
	if signer == nil {
		return nil, fmt.Errorf("project %q: git ssh_key %q is not one of the project's stored keys", a.project, a.keyName)
	}

	hostKeys, err := ssh.NewHostKeyStore(cfg.SSHConfig{
		HostKeyPolicy:  a.policy,
		KnownHostsFile: a.knownHosts,
		CAFiles:        a.caFiles,
	}, a.keys, a.project)
	if err != nil {
		return nil, fmt.Errorf("project %q: git host key store: %w", a.project, err)
	}

	return &gossh.ClientConfig{
		User:              user,
		Auth:              []gossh.AuthMethod{gossh.PublicKeys(signer)},
		HostKeyCallback:   hostKeys.Callback(),
		HostKeyAlgorithms: defaultHostKeyAlgorithms,
	}, nil
}
