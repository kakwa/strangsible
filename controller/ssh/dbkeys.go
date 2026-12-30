package ssh

import (
	"context"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/sshkey"
	"golang.org/x/crypto/ssh"
)

// SSHKeyStore is the minimal store surface needed to load stored SSH keys.
type SSHKeyStore interface {
	ProjectID(ctx context.Context, name string) (uint64, error)
	ListSSHKeys(ctx context.Context, projectID uint64) ([]store.SSHKeyRecord, error)
}

// LoadStoredSigners loads and parses stored SSH private keys for project.
// When keyName is non-empty, only that named key is parsed (erroring if missing).
func LoadStoredSigners(ctx context.Context, st SSHKeyStore, project, keyName string) ([]ssh.Signer, error) {
	id, err := st.ProjectID(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("resolve project %q: %w", project, err)
	}
	keys, err := st.ListSSHKeys(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list stored ssh keys: %w", err)
	}
	signers := make([]ssh.Signer, 0, len(keys))
	for _, k := range keys {
		if keyName != "" && k.Name != keyName {
			continue
		}
		signer, err := sshkey.Parse([]byte(k.PrivateKey), []byte(k.Passphrase))
		if err != nil {
			return nil, fmt.Errorf("stored key %q: %w", k.Name, err)
		}
		signers = append(signers, signer)
	}
	if keyName != "" && len(signers) == 0 {
		return nil, fmt.Errorf("project %q: git ssh_key %q is not one of the project's stored keys", project, keyName)
	}
	return signers, nil
}

// NewStoredKeyProvider offers every database-registered private key for one
// project, read on each dial; the project row is resolved lazily per dial.
func NewStoredKeyProvider(st SSHKeyStore, project string) SignerProvider {
	return &storedKeyProvider{store: st, project: project}
}

type storedKeyProvider struct {
	store   SSHKeyStore
	project string
}

func (p *storedKeyProvider) Signers(_ Endpoint) ([]ssh.Signer, time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	signers, err := LoadStoredSigners(ctx, p.store, p.project, "")
	return signers, time.Time{}, err
}
