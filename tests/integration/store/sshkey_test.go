package store_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/ssh"
)

func testPrivateKeyPEM() string {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	Expect(err).ToNot(HaveOccurred())
	block, err := ssh.MarshalPrivateKey(priv, "")
	Expect(err).ToNot(HaveOccurred())
	return string(pem.EncodeToMemory(block))
}

var _ = Describe("SSH keys", func() {
	It("adds, lists, and deletes project-scoped ssh keys", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		home := seedProject(GinkgoT(), d, "home")

		// Unknown project name.
		_, err := d.ProjectID(ctx, "nope")
		Expect(err).To(MatchError(store.ErrNotFound))

		keys, err := d.ListSSHKeys(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(keys).To(BeEmpty())

		pem1 := testPrivateKeyPEM()
		Expect(d.AddSSHKey(ctx, store.SSHKeyRecord{ProjectID: home, Name: "deploy", PrivateKey: pem1})).To(Succeed())
		Expect(d.AddSSHKey(ctx, store.SSHKeyRecord{ProjectID: home, Name: "deploy", PrivateKey: pem1})).
			To(MatchError(store.ErrSSHKeyExists))
		Expect(d.AddSSHKey(ctx, store.SSHKeyRecord{Name: "x", PrivateKey: pem1})).To(HaveOccurred())
		Expect(d.AddSSHKey(ctx, store.SSHKeyRecord{ProjectID: home, Name: "x"})).To(HaveOccurred())

		keys, err = d.ListSSHKeys(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(keys[0].Name).To(Equal("deploy"))
		Expect(keys[0].PrivateKey).To(Equal(pem1))

		Expect(d.DeleteSSHKey(ctx, home, "deploy")).To(Succeed())
		Expect(d.DeleteSSHKey(ctx, home, "deploy")).To(MatchError(store.ErrNotFound))
	})

	It("syncs ssh keys from project config on upsert", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		pem1 := testPrivateKeyPEM()
		pem2 := testPrivateKeyPEM()
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home",
			SSHKeys: []cfg.SSHKeySpec{{Name: "k1", PrivateKey: pem1}},
		}})).To(Succeed())
		home, err := d.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		keys, err := d.ListSSHKeys(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(keys[0].PrivateKey).To(Equal(pem1))

		// Sync updates declared key material.
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{{
			Name: "home", Path: "/tmp/home",
			SSHKeys: []cfg.SSHKeySpec{{Name: "k1", PrivateKey: pem2}},
		}})).To(Succeed())
		keys, err = d.ListSSHKeys(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(keys).To(HaveLen(1))
		Expect(keys[0].PrivateKey).To(Equal(pem2))
	})
})
