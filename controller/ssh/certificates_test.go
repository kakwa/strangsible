package ssh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/kakwa/strangsible/config"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

func TestSsh(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Ssh Suite")
}

func testSignerFile(t GinkgoTInterface, name string) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate key: %v", err))
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		Fail(fmt.Sprintf("new signer: %v", err))
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		Fail(fmt.Sprintf("marshal key: %v", err))
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		Fail(fmt.Sprintf("write key: %v", err))
	}
	return signer, path
}

func certificateFromSigner(t GinkgoTInterface, signer ssh.Signer) *ssh.Certificate {
	t.Helper()
	cert, ok := signer.PublicKey().(*ssh.Certificate)
	if !ok {
		Fail(fmt.Sprintf("signer public key = %T, want *ssh.Certificate", signer.PublicKey()))
	}
	return cert
}

var _ = Describe("InternalCAProvider", func() {
	It("issues a user certificate that verifies against the CA, caches it and refreshes after the deadline", func() {
		authority, caPath := testSignerFile(GinkgoT(), "ca_ed25519")
		conf := cfg.SSHConfig{
			Certificate: &cfg.CertificateConfig{
				Backend:     cfg.CertificateInternal,
				TTL:         time.Minute,
				Principals:  []string{"deploy"},
				KeyIDPrefix: "unit",
				Internal:    cfg.InternalCAConfig{CAKeyFile: caPath},
			},
		}
		provider, err := newInternalCAProvider(conf)
		Expect(err).ToNot(HaveOccurred())
		signers, refreshAt, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(1))
		Expect(refreshAt).To(BeTemporally(">", time.Now()))
		cert := certificateFromSigner(GinkgoT(), signers[0])
		Expect(cert.CertType).To(Equal(uint32(ssh.UserCert)))
		Expect(cert.KeyId).To(ContainSubstring("unit-"))
		Expect(cert.ValidPrincipals).To(ContainElements("ubuntu", "deploy"))
		Expect(cert.ValidBefore - cert.ValidAfter).To(BeNumerically("<=", 150))
		checker := &ssh.CertChecker{IsUserAuthority: func(key ssh.PublicKey) bool {
			return bytes.Equal(key.Marshal(), authority.PublicKey().Marshal())
		}}
		Expect(checker.CheckCert("ubuntu", cert)).To(Succeed())

		// A second call reuses the cached signer until the refresh deadline.
		cached, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(cached[0]).To(BeIdenticalTo(signers[0]))
		internal := provider.(*internalCAProvider)
		internal.refreshAt = time.Now().Add(-time.Second)
		refreshed, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(refreshed[0]).ToNot(BeIdenticalTo(signers[0]))
	})
})

var _ = Describe("Manager", func() {
	It("reuses pooled connections, redials after expiry and drops on a bare endpoint", func() {
		host, port := startTestSSHServer(GinkgoT())
		signer, _ := testSignerFile(GinkgoT(), "id_ed25519")
		provider := &fakeProvider{signers: []ssh.Signer{signer}, expires: time.Now().Add(time.Hour)}
		hostKeys, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyInsecure}, nil, "")
		Expect(err).ToNot(HaveOccurred())
		m := &Manager{
			conf:       cfg.SSHConfig{User: "deploy", Port: port},
			providers:  []SignerProvider{provider},
			clients:    map[string]*ssh.Client{},
			retired:    map[string][]*ssh.Client{},
			authExpiry: map[string]time.Time{},
			inUse:      map[string]int{},
			hostKeys:   hostKeys,
		}
		defer m.Close()

		key := "deploy@" + net.JoinHostPort(host, strconv.Itoa(port))
		ep := Endpoint{Host: host, User: "deploy", Port: port}
		first, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		// An explicitly specified endpoint reuses the same pooled connection.
		second, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(first).To(BeIdenticalTo(second))
		Expect(m.Stats().TotalDials).To(Equal(1))

		m.mu.Lock()
		m.authExpiry[key] = time.Now().Add(-time.Second)
		m.mu.Unlock()
		third, err := m.client(ep, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(third).ToNot(BeIdenticalTo(first))
		Expect(m.Stats().TotalDials).To(Equal(2))

		// drop() normalizes a bare endpoint the same way acquire does, so it
		// still evicts the normalized cache entry.
		m.drop(Endpoint{Host: host})
		Expect(m.Stats().ActiveConnections).To(Equal(0))
	})

	It("keeps an in-flight client alive across an expiry", func() {
		host, port := startTestSSHServer(GinkgoT())
		signer, _ := testSignerFile(GinkgoT(), "id_ed25519")
		hostKeys, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyInsecure}, nil, "")
		Expect(err).ToNot(HaveOccurred())
		m := &Manager{
			conf:       cfg.SSHConfig{User: "deploy", Port: port},
			providers:  []SignerProvider{&staticSignerProvider{signers: []ssh.Signer{signer}}},
			clients:    map[string]*ssh.Client{},
			retired:    map[string][]*ssh.Client{},
			authExpiry: map[string]time.Time{},
			inUse:      map[string]int{},
			hostKeys:   hostKeys,
		}
		defer m.Close()

		inFlight, key, err := m.acquire(Endpoint{Host: host})
		Expect(err).ToNot(HaveOccurred())
		m.mu.Lock()
		m.authExpiry[key] = time.Now().Add(-time.Second)
		m.mu.Unlock()

		fresh, err := m.client(Endpoint{Host: host, User: "deploy", Port: port}, key)
		Expect(err).ToNot(HaveOccurred())
		Expect(fresh).ToNot(BeIdenticalTo(inFlight))
		Expect(m.Stats().TotalDials).To(Equal(2))
		session, err := inFlight.NewSession()
		Expect(err).ToNot(HaveOccurred())
		_ = session.Close()
		m.release(key)
	})
})

type fakeProvider struct {
	mu      sync.Mutex
	signers []ssh.Signer
	expires time.Time
	calls   int
}

func (p *fakeProvider) Signers(Endpoint) ([]ssh.Signer, time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.signers, p.expires, nil
}

func (p *fakeProvider) Close() error { return nil }

func startTestSSHServer(t GinkgoTInterface) (string, int) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate host key: %v", err))
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		Fail(fmt.Sprintf("host signer: %v", err))
	}
	conf := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	conf.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		Fail(fmt.Sprintf("listen: %v", err))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveTestSSH(conn, conf)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		Fail(fmt.Sprintf("split address: %v", err))
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		Fail(fmt.Sprintf("parse port: %v", err))
	}
	return host, port
}

func serveTestSSH(conn net.Conn, conf *ssh.ServerConfig) {
	serverConn, channels, requests, err := ssh.NewServerConn(conn, conf)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.Prohibited, "test server")
			continue
		}
		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range channelRequests {
				_ = req.Reply(req.Type == "exec" || req.Type == "subsystem", nil)
			}
		}()
		go func() {
			_, _ = io.Copy(io.Discard, channel)
			_ = channel.Close()
		}()
	}
}
