package ssh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
		_, subjectPath := testSignerFile(GinkgoT(), "id_ed25519")
		authority, caPath := testSignerFile(GinkgoT(), "ca_ed25519")
		conf := cfg.SSHConfig{
			PrivateKeyFile: subjectPath,
			Certificate: &cfg.CertificateConfig{
				Backend:     cfg.CertificateInternal,
				TTL:         time.Minute,
				Principals:  []string{"deploy"},
				KeyIDPrefix: "unit",
				Internal:    cfg.InternalCAConfig{CAKeyFile: caPath},
			},
		}
		provider, err := newSignerProvider(conf, nil)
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

var _ = Describe("VaultProvider", func() {
	It("logs in once, signs through Vault and refreshes the certificate after the deadline", func() {
		_, subjectPath := testSignerFile(GinkgoT(), "id_ed25519")
		authority, _ := testSignerFile(GinkgoT(), "vault_ca_ed25519")
		var logins, signs int
		var mu sync.Mutex

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/auth/approle/login":
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					Fail(fmt.Sprintf("login body: %v", err))
				}
				if body["role_id"] != "role" || body["secret_id"] != "secret" {
					Fail(fmt.Sprintf("login credentials = %v", body))
				}
				mu.Lock()
				logins++
				mu.Unlock()
				_, _ = w.Write([]byte(`{"auth":{"client_token":"vault-token","lease_duration":3600}}`))
			case "/v1/ssh-lab/sign/strangsible":
				if got := r.Header.Get("X-Vault-Token"); got != "vault-token" {
					Fail(fmt.Sprintf("X-Vault-Token = %q", got))
				}
				if got := r.Header.Get("X-Vault-Namespace"); got != "lab" {
					Fail(fmt.Sprintf("X-Vault-Namespace = %q", got))
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					Fail(fmt.Sprintf("sign body: %v", err))
				}
				if body["ttl"] != "2m0s" || body["valid_principals"] != "ubuntu,deploy" {
					Fail(fmt.Sprintf("sign request = %v", body))
				}
				key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(body["public_key"]))
				if err != nil {
					Fail(fmt.Sprintf("public_key: %v", err))
				}
				now := time.Now()
				cert := &ssh.Certificate{
					Key:             key,
					CertType:        ssh.UserCert,
					KeyId:           body["key_id"],
					ValidPrincipals: []string{"deploy", "ubuntu"},
					ValidAfter:      uint64(now.Add(-time.Minute).Unix()),
					ValidBefore:     uint64(now.Add(2 * time.Minute).Unix()),
				}
				if err := cert.SignCert(rand.Reader, authority); err != nil {
					Fail(fmt.Sprintf("sign cert: %v", err))
				}
				mu.Lock()
				signs++
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]string{"signed_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(cert)))},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		conf := cfg.SSHConfig{
			PrivateKeyFile: subjectPath,
			Certificate: &cfg.CertificateConfig{
				Backend:     cfg.CertificateVault,
				TTL:         2 * time.Minute,
				Principals:  []string{"deploy"},
				KeyIDPrefix: "vault-test",
				Vault: cfg.VaultCertificateConfig{
					Addr:      server.URL,
					Namespace: "lab",
					Mount:     "ssh-lab",
					Role:      "strangsible",
					RoleID:    "role",
					SecretID:  "secret",
				},
			},
		}
		provider, err := newSignerProvider(conf, nil)
		Expect(err).ToNot(HaveOccurred())
		signers, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		cert := certificateFromSigner(GinkgoT(), signers[0])
		checker := &ssh.CertChecker{IsUserAuthority: func(key ssh.PublicKey) bool {
			return bytes.Equal(key.Marshal(), authority.PublicKey().Marshal())
		}}
		Expect(checker.CheckCert("ubuntu", cert)).To(Succeed())
		cached, _, err := provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		Expect(cached[0]).To(BeIdenticalTo(signers[0]))

		vault := provider.(*vaultProvider)
		vault.refreshAt = time.Now().Add(-time.Second)
		_, _, err = provider.Signers(Endpoint{User: "ubuntu"})
		Expect(err).ToNot(HaveOccurred())
		mu.Lock()
		defer mu.Unlock()
		Expect(logins).To(Equal(1))
		Expect(signs).To(Equal(2))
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
			provider:   provider,
			clients:    map[string]*ssh.Client{},
			retired:    map[string][]*ssh.Client{},
			authExpiry: map[string]time.Time{},
			inUse:      map[string]int{},
			hostKeys:   hostKeys,
		}
		defer m.Close()

		first, err := m.client(Endpoint{Host: host})
		Expect(err).ToNot(HaveOccurred())
		// An explicitly specified endpoint reuses the same pooled connection.
		second, err := m.client(Endpoint{Host: host, User: "deploy", Port: port})
		Expect(err).ToNot(HaveOccurred())
		Expect(first).To(BeIdenticalTo(second))
		Expect(m.Stats().TotalDials).To(Equal(1))

		key := "deploy@" + net.JoinHostPort(host, strconv.Itoa(port))
		m.mu.Lock()
		m.authExpiry[key] = time.Now().Add(-time.Second)
		m.mu.Unlock()
		third, err := m.client(Endpoint{Host: host})
		Expect(err).ToNot(HaveOccurred())
		Expect(third).ToNot(BeIdenticalTo(first))
		Expect(m.Stats().TotalDials).To(Equal(2))

		// drop() applies the same defaults as client(), so a bare endpoint still
		// evicts the normalized cache entry.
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
			provider:   &staticSignerProvider{signers: []ssh.Signer{signer}},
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

		fresh, err := m.client(Endpoint{Host: host})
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
