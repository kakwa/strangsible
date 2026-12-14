package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

var _ = Describe("Multi", func() {
	var (
		ts    *testServer
		home  *Manager
		lab   *Manager
		multi *Multi
		ep    Endpoint
	)

	BeforeEach(func() {
		ts = newTestServer(GinkgoT())
		home, _ = newTestManager(GinkgoT(), ts)
		lab, _ = newTestManager(GinkgoT(), ts)
		var err error
		multi, err = NewMulti(map[string]*Manager{
			"home/site": home,
			"lab/dns":   lab,
		})
		Expect(err).ToNot(HaveOccurred())
		host, port := ts.addr()
		ep = Endpoint{Host: host, Port: port}
	})
	AfterEach(func() {
		if multi != nil {
			multi.Close()
		}
	})

	It("builds an empty dispatcher when no manager is given", func() {
		m, err := NewMulti(nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(m).ToNot(BeNil())
		Expect(m.SetActive("home/site")).ToNot(Succeed())
		m.Close() // must not panic
		var nilMulti *Multi
		nilMulti.Close() // must not panic
	})

	It("refuses to serve requests without an active scope", func() {
		_, err := multi.Exec(Endpoint{Host: "h"}, "echo hi", nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no active scope"))

		err = multi.Put(Endpoint{Host: "h"}, "f", []byte("x"), 0)
		Expect(err).To(HaveOccurred())

		_, err = multi.Fetch(Endpoint{Host: "h"}, "f")
		Expect(err).To(HaveOccurred())

		_, err = multi.Rsync(Endpoint{Host: "h"}, nil, "l", "r", true, "")
		Expect(err).To(HaveOccurred())
	})

	It("dispatches exec, put and fetch to the active scope", func() {
		Expect(multi.SetActive("home/site")).To(Succeed())
		res, err := multi.Exec(ep, "echo hi", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Stdout).To(Equal([]byte("hi\n")))

		Expect(multi.SetActive("lab/dns")).To(Succeed())
		Expect(multi.Put(ep, "file.txt", []byte("data"), 0o600)).To(Succeed())
		content, err := multi.Fetch(ep, "file.txt")
		Expect(err).ToNot(HaveOccurred())
		Expect(content).To(Equal([]byte("data")))
	})

	It("rejects unknown scopes and clears the active one", func() {
		Expect(multi.SetActive("home/site")).To(Succeed())
		Expect(multi.SetActive("nowhere")).To(MatchError(ContainSubstring("no SSH manager")))

		multi.ClearActive()
		_, err := multi.Exec(ep, "echo hi", nil)
		Expect(err).To(HaveOccurred())
	})

	It("executes a native rsync through the active scope", func() {
		if _, err := exec.LookPath("rsync"); err != nil {
			Skip("rsync binary not available")
		}
		local := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(local, "a.txt"), []byte("hello"), 0o644)).To(Succeed())

		Expect(multi.SetActive("home/site")).To(Succeed())
		// The trailing slash copies the directory's contents into dest.
		res, err := multi.Rsync(ep, []string{"-a"}, local+"/", "dest", true, "rsync")
		Expect(err).ToNot(HaveOccurred())
		Expect(res.ReturnCode).To(Equal(0))

		data, err := os.ReadFile(filepath.Join(ts.root, "dest", "a.txt"))
		Expect(err).ToNot(HaveOccurred())
		Expect(data).To(Equal([]byte("hello")))
	})
})

var _ = Describe("Manager pool internals", func() {
	It("retires a pooled connection whose auth has expired", func() {
		ts := newTestServer(GinkgoT())
		mgr, ep := newTestManager(GinkgoT(), ts)
		defer mgr.Close()

		_, err := mgr.client(ep)
		Expect(err).ToNot(HaveOccurred())
		Expect(mgr.Stats().TotalDials).To(Equal(1))

		// Force the pooled connection to be expired.
		mgr.mu.Lock()
		for key := range mgr.clients {
			mgr.authExpiry[key] = time.Now().Add(-time.Second)
		}
		mgr.mu.Unlock()

		// The expired client is retired and replaced by a fresh dial.
		_, err = mgr.client(ep)
		Expect(err).ToNot(HaveOccurred())
		stats := mgr.Stats()
		Expect(stats.TotalDials).To(Equal(2))
		Expect(stats.ActiveConnections).To(Equal(1))

		Eventually(func() int64 { return ts.open.Load() }, 2*time.Second).Should(Equal(int64(1)))
	})
})

// keyPEMPair generates a key and returns its PEM and public key.
func keyPEMPair(t GinkgoTInterface) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), pub
}

// keyPEMPairWithPassphrase is keyPEMPair for a passphrase-protected key.
func keyPEMPairWithPassphrase(t GinkgoTInterface, passphrase string) (string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), pub
}

func mustProjectID(t GinkgoTInterface, db *store.DB, name string) uint64 {
	t.Helper()
	id, err := db.ProjectID(context.Background(), name)
	if err != nil {
		t.Fatalf("project %q: %v", name, err)
	}
	return id
}

var _ = Describe("StoredKeyProvider", func() {
	var (
		db  *store.DB
		ctx = context.Background()
	)

	BeforeEach(func() {
		var err error
		db, err = store.Open(ctx, filepath.Join(GinkgoT().TempDir(), "keys.db"))
		Expect(err).ToNot(HaveOccurred())
		Expect(db.SyncProjects(ctx, []cfg.ProjectConfig{{Name: "home", Path: "/tmp/home"}})).To(Succeed())
	})
	AfterEach(func() {
		if db != nil {
			Expect(db.Close()).To(Succeed())
			db = nil
		}
	})

	It("offers the stored keys of a project on every dial", func() {
		pem1, pub1 := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "deploy",
			PrivateKey: pem1,
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		signers, expires, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(expires).To(BeZero())
		Expect(signers).To(HaveLen(1))
		Expect(signers[0].PublicKey()).To(Equal(pub1))
		Expect(provider.Close()).To(Succeed())

		// A second key is picked up on the next dial without a restart.
		pem2, pub2 := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "extra",
			PrivateKey: pem2,
		})).To(Succeed())
		signers, _, err = provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(2))
		Expect(signers[1].PublicKey()).To(Equal(pub2))
	})

	It("unwraps passphrase-protected stored keys", func() {
		pem, pub := keyPEMPairWithPassphrase(GinkgoT(), "s3cret")
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "locked",
			PrivateKey: pem,
			Passphrase: "s3cret",
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		signers, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).ToNot(HaveOccurred())
		Expect(signers).To(HaveLen(1))
		Expect(signers[0].PublicKey()).To(Equal(pub))
	})

	It("fails on an unknown project", func() {
		provider := NewStoredKeyProvider(db, "nope")
		_, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("nope"))
	})

	It("fails when a stored key cannot be parsed", func() {
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "broken",
			PrivateKey: "not a key",
		})).To(Succeed())

		provider := NewStoredKeyProvider(db, "home")
		_, _, err := provider.Signers(Endpoint{Host: "h"})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("broken"))
	})

	It("authenticates a real connection with the stored key", func() {
		ts := newTestServer(GinkgoT())
		pem, _ := keyPEMPair(GinkgoT())
		Expect(db.AddSSHKey(ctx, store.SSHKeyRecord{
			ProjectID:  mustProjectID(GinkgoT(), db, "home"),
			Name:       "deploy",
			PrivateKey: pem,
		})).To(Succeed())

		// No static credentials: the stored key is the only signer.
		host, port := ts.addr()
		mgr, err := New(cfg.SSHConfig{
			User:          "test",
			Port:          port,
			HostKeyPolicy: cfg.PolicyInsecure,
		}, WithSigners(NewStoredKeyProvider(db, "home")))
		Expect(err).ToNot(HaveOccurred())
		defer mgr.Close()

		res, err := mgr.Exec(Endpoint{Host: host, Port: port}, "echo stored", nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.Stdout).To(Equal([]byte("stored\n")))
	})
})

var _ = Describe("BuildMulti", func() {
	It("builds one manager per playbook keyed by project and playbook name", func() {
		keyPath, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", PrivateKeyFile: keyPath, HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}

		multi, err := BuildMulti(projects, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi).ToNot(BeNil())
		Expect(multi.SetActive("home/site")).To(Succeed())
		multi.Close()
	})

	It("registers per-scope key providers", func() {
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}
		provider := NewStoredKeyProvider(nil, "home")
		multi, err := BuildMulti(projects, map[string]SignerProvider{"home/site": provider}, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi.SetActive("home/site")).To(Succeed())
		multi.Close()
	})

	It("propagates manager construction errors", func() {
		projects := []cfg.ProjectConfig{{
			Name: "home",
			Path: "/tmp/home",
			Playbooks: []cfg.PlaybookConfig{
				{Name: "site", ProjectName: "home", Options: cfg.PlaybookOptions{
					SSH: cfg.SSHConfig{User: "u", PrivateKeyFile: "/nonexistent/key", HostKeyPolicy: cfg.PolicyInsecure},
				}},
			},
		}}
		_, err := BuildMulti(projects, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("home"))
		Expect(err.Error()).To(ContainSubstring("site"))
	})

	It("builds an empty dispatcher when no playbook is configured", func() {
		multi, err := BuildMulti(nil, nil, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(multi).ToNot(BeNil())
		multi.Close()
	})
})

var _ = Describe("Multi.Replace", func() {
	It("keeps managers of unchanged scopes and adopts new ones", func() {
		ts := newTestServer(GinkgoT())
		keyPath, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		conf := cfg.SSHConfig{User: "test", Port: 22, PrivateKeyFile: keyPath, HostKeyPolicy: cfg.PolicyInsecure}
		homeA, err := New(conf)
		Expect(err).ToNot(HaveOccurred())
		homeB, err := New(conf) // identical configuration
		Expect(err).ToNot(HaveOccurred())
		defer homeB.Close()
		lab, _ := newTestManager(GinkgoT(), ts)

		multi, err := NewMulti(map[string]*Manager{"home/site": homeA})
		Expect(err).ToNot(HaveOccurred())
		defer multi.Close()

		next, err := NewMulti(map[string]*Manager{"home/site": homeB, "lab/dns": lab})
		Expect(err).ToNot(HaveOccurred())
		multi.Replace(next)

		Expect(multi.managers["home/site"]).To(BeIdenticalTo(homeA))
		Expect(multi.managers["lab/dns"]).To(Equal(lab))
		Expect(multi.SetActive("home/site")).To(Succeed())
		Expect(multi.SetActive("lab/dns")).To(Succeed())
		Expect(multi.SetActive("other/none")).ToNot(Succeed())
	})

	It("adopts managers whose configuration changed and drops removed scopes", func() {
		keyA, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		keyB, _ := writeKeyPEM(GinkgoT(), GinkgoT().TempDir())
		confA := cfg.SSHConfig{User: "test", Port: 22, PrivateKeyFile: keyA, HostKeyPolicy: cfg.PolicyInsecure}
		confB := cfg.SSHConfig{User: "other", Port: 22, PrivateKeyFile: keyB, HostKeyPolicy: cfg.PolicyInsecure}
		oldMgr, err := New(confA)
		Expect(err).ToNot(HaveOccurred())
		newMgr, err := New(confB)
		Expect(err).ToNot(HaveOccurred())

		multi, err := NewMulti(map[string]*Manager{"home/site": oldMgr})
		Expect(err).ToNot(HaveOccurred())
		defer multi.Close()

		next, err := NewMulti(map[string]*Manager{"home/site": newMgr})
		Expect(err).ToNot(HaveOccurred())
		multi.Replace(next)

		Expect(multi.managers["home/site"]).To(BeIdenticalTo(newMgr))
		Expect(multi.SetActive("home/site")).To(Succeed())
	})

	It("drops the active scope when its manager disappears", func() {
		ts := newTestServer(GinkgoT())
		mgr, ep := newTestManager(GinkgoT(), ts)

		multi, err := NewMulti(map[string]*Manager{"home/site": mgr})
		Expect(err).ToNot(HaveOccurred())
		defer multi.Close()
		Expect(multi.SetActive("home/site")).To(Succeed())

		empty, err := NewMulti(nil)
		Expect(err).ToNot(HaveOccurred())
		multi.Replace(empty)

		_, err = multi.Exec(ep, "echo hi", nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("no active scope"))
	})
})
