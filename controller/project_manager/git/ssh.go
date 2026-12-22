package git

import (
	"context"
	"fmt"
	"time"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ssh"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/sshkey"
	gossh "golang.org/x/crypto/ssh"
)

// defaultHostKeyAlgorithms prefers ed25519, then ECDSA and RSA. It must be set
// explicitly: go-git would otherwise load a known_hosts database when it is empty.
var defaultHostKeyAlgorithms = []string{
	gossh.KeyAlgoED25519,
	gossh.KeyAlgoECDSA256,
	gossh.KeyAlgoRSASHA256,
	gossh.KeyAlgoRSA,
}

// KeyStore is the narrow store view SSH git authentication needs: the project's
// client key pool and host key decisions; *store.DB implements it.
type KeyStore interface {
	ssh.HostKeyDB
	// ListSSHKeys returns the private keys stored for one project, in name
	// order.
	ListSSHKeys(ctx context.Context, projectID uint64) ([]store.SSHKeyRecord, error)
}

// SSHAuth builds the go-git SSH client config for one project's git remote. Keys
// are read from the stored pool per connection; host keys use the shared store.
type SSHAuth struct {
	project    string
	keyName    string
	policy     cfg.HostKeyPolicy
	knownHosts string
	caFiles    []string
	keys       KeyStore
}

// NewSSHAuth returns the SSH authentication for a project's git remote; the host
// key policy defaults to api. A nil keys makes client building fail, not fall back.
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

// ClientConfig implements gitclient.SSHAuth: it authenticates with the project's
// stored key and verifies the host key per policy, so no agent/known_hosts fallback.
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
		signer, err = sshkey.Parse([]byte(k.PrivateKey), []byte(k.Passphrase))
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
