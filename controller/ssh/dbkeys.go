package ssh

import (
	"context"
	"fmt"
	"time"

	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/sshkey"
	"golang.org/x/crypto/ssh"
)

// NewStoredKeyProvider offers every database-registered private key for one
// project, read on each dial; the project row is resolved lazily per dial.
func NewStoredKeyProvider(st store.Store, project string) SignerProvider {
	return &storedKeyProvider{store: st, project: project}
}

type storedKeyProvider struct {
	store   store.Store
	project string
}

func (p *storedKeyProvider) Signers(ep Endpoint) ([]ssh.Signer, time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	id, err := p.store.ProjectID(ctx, p.project)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("resolve project %q: %w", p.project, err)
	}
	keys, err := p.store.ListSSHKeys(ctx, id)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("list stored ssh keys: %w", err)
	}

	signers := make([]ssh.Signer, 0, len(keys))
	for _, k := range keys {
		signer, err := sshkey.Parse([]byte(k.PrivateKey), []byte(k.Passphrase))
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("stored key %q: %w", k.Name, err)
		}
		signers = append(signers, signer)
	}
	return signers, time.Time{}, nil
}

func (p *storedKeyProvider) Close() error { return nil }
