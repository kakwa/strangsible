package git

import (
	"context"
	"fmt"
	"time"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller/ssh"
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
	ssh.SSHKeyStore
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
	signers, err := ssh.LoadStoredSigners(dbCtx, a.keys, a.project, a.keyName)
	if err != nil {
		return nil, err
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
		Auth:              []gossh.AuthMethod{gossh.PublicKeys(signers...)},
		HostKeyCallback:   hostKeys.Callback(),
		HostKeyAlgorithms: defaultHostKeyAlgorithms,
	}, nil
}
