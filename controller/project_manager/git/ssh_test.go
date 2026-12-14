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
	"net"
	"net/url"
	"os"
	"path/filepath"

	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	gossh "golang.org/x/crypto/ssh"
)

// fakeKeyStore is an in-memory KeyStore: it serves a fixed project ID and
// key pool, and records the host key decisions the callback makes.
type fakeKeyStore struct {
	id       uint64
	keys     []store.SSHKeyRecord
	hostKeys []store.HostKeyRecord

	projectErr error
	listErr    error

	saved    []store.HostKeyRecord
	approved []string
	rejected []string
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

func (f *fakeKeyStore) ApproveHostKey(_ context.Context, _ uint64, host, fingerprint string) error {
	f.approved = append(f.approved, host+"/"+fingerprint)
	return nil
}

func (f *fakeKeyStore) RejectHostKey(_ context.Context, _ uint64, host string) error {
	f.rejected = append(f.rejected, host)
	return nil
}

// newTestKey returns the PEM-encoded PKCS#8 private key of a fresh ed25519
// key, the key itself, and its authorized-keys representation.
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
