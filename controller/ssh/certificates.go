package ssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kakwa/strangsible/config"
	"golang.org/x/crypto/ssh"
)

// SignerProvider supplies SSH user signers for one dial. The returned time is
// the moment a connection authenticated with those signers must be dropped and
// re-established; the zero value means the credentials do not expire.
type SignerProvider interface {
	Signers(Endpoint) ([]ssh.Signer, time.Time, error)
	Close() error
}

// staticSignerProvider keeps the historical behavior of offering the same
// private key, agent keys and optional <key>-cert.pub on every dial.
type staticSignerProvider struct {
	signers []ssh.Signer
}

func (p *staticSignerProvider) Signers(Endpoint) ([]ssh.Signer, time.Time, error) {
	return p.signers, time.Time{}, nil
}

func (p *staticSignerProvider) Close() error { return nil }

func newSignerProvider(conf cfg.SSHConfig, static []ssh.Signer) (SignerProvider, error) {
	if conf.Certificate == nil {
		return &staticSignerProvider{signers: static}, nil
	}
	// Certificate mode uses an ephemeral subject keypair generated per
	// refresh. The private key stays in memory; only the public key is
	// signed by the CA.
	return newInternalCAProvider(conf)
}

// certPrincipals always includes the actual login user, even when the config
// only lists shared principal names.
func certPrincipals(configured []string, user string) []string {
	out := make([]string, 0, len(configured)+1)
	seen := map[string]bool{}
	for _, p := range append([]string{user}, configured...) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// renewalDeadline stops using a connection slightly before its certificate
// expires, so an in-flight task cannot fail mid-run on expiry.
func renewalDeadline(validBefore time.Time, ttl time.Duration) time.Time {
	now := time.Now()
	if validBefore.Before(now) || validBefore.IsZero() {
		validBefore = now.Add(ttl)
	}
	margin := min(max(ttl/10, time.Second), 30*time.Second)
	deadline := validBefore.Add(-margin)
	if !deadline.After(now) {
		deadline = validBefore
	}
	return deadline
}

// internalCAProvider signs short-lived user certificates with a local CA key.
// A fresh ephemeral subject keypair is generated on each refresh; only the
// public key is signed, and the private key never leaves memory.
type internalCAProvider struct {
	authority   ssh.Signer
	principals  []string
	keyIDPrefix string
	ttl         time.Duration

	mu        sync.Mutex
	signer    ssh.Signer
	refreshAt time.Time
}

func newInternalCAProvider(conf cfg.SSHConfig) (SignerProvider, error) {
	path := conf.Certificate.Internal.CAKeyFile
	if path == "" {
		return nil, fmt.Errorf("internal certificate backend requires ca_key_file")
	}
	//nolint:gosec // G304: the CA key path is operator configuration
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read SSH certificate CA key %q: %w", path, err)
	}
	authority, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("parse SSH certificate CA key %q: %w", path, err)
	}
	return &internalCAProvider{
		authority:   authority,
		principals:  append([]string(nil), conf.Certificate.Principals...),
		keyIDPrefix: conf.Certificate.KeyIDPrefix,
		ttl:         conf.Certificate.TTL,
	}, nil
}

func generateSubjectSigner() (ssh.Signer, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral SSH subject key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, fmt.Errorf("build ephemeral SSH subject signer: %w", err)
	}
	return signer, nil
}

func (p *internalCAProvider) Signers(ep Endpoint) ([]ssh.Signer, time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now().UTC()
	if p.signer != nil && now.Before(p.refreshAt) {
		return []ssh.Signer{p.signer}, p.refreshAt, nil
	}

	subject, err := generateSubjectSigner()
	if err != nil {
		return nil, time.Time{}, err
	}

	validBefore := now.Add(p.ttl)
	cert := &ssh.Certificate{
		Key:             subject.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           fmt.Sprintf("%s-%d", p.keyIDPrefix, now.Unix()),
		ValidPrincipals: certPrincipals(p.principals, ep.User),
		// Both timestamps are now-relative, hence after the Unix epoch.
		ValidAfter:  uint64(now.Add(-time.Minute).Unix()), //nolint:gosec // G115: now-relative, after the Unix epoch
		ValidBefore: uint64(validBefore.Unix()),           //nolint:gosec // G115: now-relative, after the Unix epoch
	}
	if err := cert.SignCert(rand.Reader, p.authority); err != nil {
		return nil, time.Time{}, fmt.Errorf("sign SSH user certificate: %w", err)
	}
	signer, err := ssh.NewCertSigner(cert, subject)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("create certificate signer: %w", err)
	}
	p.signer = signer
	p.refreshAt = renewalDeadline(validBefore, p.ttl)
	return []ssh.Signer{p.signer}, p.refreshAt, nil
}

func (p *internalCAProvider) Close() error { return nil }
