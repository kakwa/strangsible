package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/kakwa/strangsible/config"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

func testKey(t GinkgoTInterface) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Fail(fmt.Sprintf("generate key: %v", err))
	}
	key, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		Fail(fmt.Sprintf("new public key: %v", err))
	}
	return key
}

func testAddr(host string) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22, Zone: host}
}

// newHostKeyTestDB opens a SQLite store with the given projects already
// synced, so host-key stores can resolve their project ID.
func newHostKeyTestDB(t GinkgoTInterface, names ...string) *store.DB {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "hostkeys.db"))
	if err != nil {
		Fail(fmt.Sprintf("store.Open: %v", err))
	}
	t.Cleanup(func() { _ = db.Close() })
	projects := make([]cfg.ProjectConfig, 0, len(names))
	for _, name := range names {
		projects = append(projects, cfg.ProjectConfig{Name: name, Path: "/tmp/" + name})
	}
	if err := db.SyncProjects(ctx, projects); err != nil {
		Fail(fmt.Sprintf("SyncProjects: %v", err))
	}
	return db
}

// pendingKeys lists the host keys of a project that still need a decision;
// it replaces the removed HostKeyStore.Pending helper.
func pendingKeys(t GinkgoTInterface, db *store.DB, project string) []store.HostKeyRecord {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	keys, err := db.ListHostKeys(ctx, id)
	if err != nil {
		Fail(fmt.Sprintf("ListHostKeys: %v", err))
	}
	out := make([]store.HostKeyRecord, 0, len(keys))
	for _, key := range keys {
		if key.Status != store.HostKeyApproved {
			out = append(out, key)
		}
	}
	return out
}

// approveHostKey trusts a pending host key; it replaces the removed
// HostKeyStore.Approve helper.
func approveHostKey(t GinkgoTInterface, db *store.DB, project, host, fingerprint string) {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	if err := db.ApproveHostKey(ctx, id, host, fingerprint); err != nil {
		Fail(fmt.Sprintf("ApproveHostKey: %v", err))
	}
}

// rejectHostKey removes a pending host key; it replaces the removed
// HostKeyStore.Reject helper.
func rejectHostKey(t GinkgoTInterface, db *store.DB, project, host string) {
	t.Helper()
	ctx := context.Background()
	id, err := db.ProjectID(ctx, project)
	if err != nil {
		Fail(fmt.Sprintf("ProjectID: %v", err))
	}
	if err := db.RejectHostKey(ctx, id, host); err != nil {
		Fail(fmt.Sprintf("RejectHostKey: %v", err))
	}
}

// encodeKey base64-encodes a public key; it replaces the removed EncodeKey
// helper, which had no production callers.
func encodeKey(key ssh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(key.Marshal())
}

var _ = Describe("HostKeyStore", func() {
	It("queues a new key for approval, persists approval and rejects a changed key", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		conf := cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}

		keys, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())
		fingerprint := ssh.FingerprintSHA256(key)

		// First connection: key is pending.
		Expect(keys.Callback()("example.com:22", testAddr("example.com"), key)).To(HaveOccurred())
		pending := pendingKeys(GinkgoT(), db, "home")
		Expect(pending).To(HaveLen(1))
		Expect(pending[0].Fingerprint).To(Equal(fingerprint))
		Expect(pending[0].Status).To(Equal(store.HostKeyPending))

		// Approve and reconnect.
		approveHostKey(GinkgoT(), db, "home", "example.com", fingerprint)
		Expect(keys.Callback()("example.com:22", testAddr("example.com"), key)).To(Succeed())
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())

		// Persisted across restarts: a new store on the same database sees it.
		reloaded, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		Expect(reloaded.Callback()("example.com:22", testAddr("example.com"), key)).To(Succeed())

		// Changed key is rejected and queued for approval.
		other := testKey(GinkgoT())
		err = reloaded.Callback()("example.com:22", testAddr("example.com"), other)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("changed"))
		pending = pendingKeys(GinkgoT(), db, "home")
		Expect(pending).To(HaveLen(1))
		Expect(pending[0].Status).To(Equal("rejected"))
	})

	It("accepts first and repeated keys without pending entries under the auto policy", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		store, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAuto}, db, "home")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())

		Expect(store.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(store.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())
	})

	It("removes a pending key on reject", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		store, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}, db, "home")
		Expect(err).ToNot(HaveOccurred())
		_ = store.Callback()("host:22", testAddr("host"), testKey(GinkgoT()))

		rejectHostKey(GinkgoT(), db, "home", "host")
		Expect(pendingKeys(GinkgoT(), db, "home")).To(BeEmpty())
	})

	It("keeps pending decisions independent per project", func() {
		db := newHostKeyTestDB(GinkgoT(), "home", "lab")
		conf := cfg.SSHConfig{HostKeyPolicy: cfg.PolicyAPI}
		home, err := NewHostKeyStore(conf, db, "home")
		Expect(err).ToNot(HaveOccurred())
		lab, err := NewHostKeyStore(conf, db, "lab")
		Expect(err).ToNot(HaveOccurred())
		key := testKey(GinkgoT())

		// The same host in two projects has independent pending decisions.
		Expect(home.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		Expect(lab.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		approveHostKey(GinkgoT(), db, "home", "host", ssh.FingerprintSHA256(key))
		Expect(home.Callback()("host:22", testAddr("host"), key)).To(Succeed())
		Expect(lab.Callback()("host:22", testAddr("host"), key)).To(HaveOccurred())
		Expect(pendingKeys(GinkgoT(), db, "lab")).To(HaveLen(1))
	})

	It("builds stores for the file and database policies and rejects invalid ones", func() {
		db := newHostKeyTestDB(GinkgoT(), "home")
		for _, policy := range []cfg.HostKeyPolicy{"api", "auto", "insecure"} {
			conf := cfg.SSHConfig{HostKeyPolicy: policy}
			_, err := NewHostKeyStore(conf, db, "home")
			Expect(err).ToNot(HaveOccurred(), fmt.Sprintf("policy %q", policy))
		}

		// API and auto policies need a store and a project.
		_, err := NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: "api"}, nil, "home")
		Expect(err).To(HaveOccurred())
		_, err = NewHostKeyStore(cfg.SSHConfig{HostKeyPolicy: "auto"}, db, "")
		Expect(err).To(HaveOccurred())

		// CA policy without any CA files is an error.
		conf := cfg.SSHConfig{HostKeyPolicy: "ca"}
		_, err = NewHostKeyStore(conf, nil, "")
		Expect(err).To(HaveOccurred())

		// Unknown policy is an error.
		conf.HostKeyPolicy = "bogus"
		_, err = NewHostKeyStore(conf, nil, "")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("encodeKey", func() {
	It("produces standard base64", func() {
		key := testKey(GinkgoT())
		encoded := encodeKey(key)
		_, err := base64.StdEncoding.DecodeString(encoded)
		Expect(err).ToNot(HaveOccurred())
	})
})

var _ = Describe("Manager", func() {
	It("reports zero stats for an empty manager and for nil", func() {
		m := &Manager{clients: map[string]*ssh.Client{}}
		stats := m.Stats()
		Expect(stats.ActiveConnections).To(Equal(0))
		Expect(stats.TotalDials).To(Equal(0))

		var nilManager *Manager
		Expect(nilManager.Stats()).To(Equal(Stats{}))
	})
})

var _ = Describe("loadSigner", func() {
	It("loads a private key from a file", func() {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		Expect(err).ToNot(HaveOccurred())
		pemBytes, err := ssh.MarshalPrivateKey(priv, "")
		Expect(err).ToNot(HaveOccurred())
		path := filepath.Join(GinkgoT().TempDir(), "id_ed25519")
		Expect(os.WriteFile(path, pem.EncodeToMemory(pemBytes), 0o600)).To(Succeed())

		signer, err := loadSigner(path, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(signer).ToNot(BeNil())
	})
})
