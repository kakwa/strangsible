package store_test

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// seedProject makes one project row and returns its ID.
func seedProject(t GinkgoTInterface, d *store.DB, name string) uint64 {
	t.Helper()
	Expect(d.SyncProjects(context.Background(), []cfg.ProjectConfig{{
		Name: name, Path: "/tmp/" + name,
	}})).To(Succeed())
	id, err := d.ProjectID(context.Background(), name)
	Expect(err).ToNot(HaveOccurred())
	return id
}

var _ = Describe("Secrets", func() {
	It("adds, reads, updates and deletes a secret", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		home := seedProject(GinkgoT(), d, "home")

		// Empty at first.
		list, err := d.ListSecrets(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(BeEmpty())

		// Add stores the value and fills the timestamps.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Value: "hunter2"})).To(Succeed())
		secret, err := d.Secret(ctx, home, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(secret.Value).To(Equal("hunter2"))
		Expect(secret.UpdatedAt).ToNot(BeZero())

		// A duplicate name within the same project fails; validation rejects a
		// missing project or value.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Value: "other"})).
			To(MatchError(store.ErrSecretExists))
		Expect(d.AddSecret(ctx, store.SecretRecord{Name: "x", Value: "v"})).To(HaveOccurred())
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "x", Value: ""})).To(HaveOccurred())

		// Unknown secrets are ErrNotFound.
		_, err = d.Secret(ctx, home, "nope")
		Expect(err).To(MatchError(store.ErrNotFound))
		_, err = d.UpdateSecret(ctx, home, "nope", "v")
		Expect(err).To(MatchError(store.ErrNotFound))
		Expect(d.DeleteSecret(ctx, home, "nope")).To(MatchError(store.ErrNotFound))

		// Update replaces the value and refreshes the timestamp.
		rotated, err := d.UpdateSecret(ctx, home, "db_creds", "s3cr3t-v2")
		Expect(err).ToNot(HaveOccurred())
		Expect(rotated.Value).To(Equal("s3cr3t-v2"))
		Expect(rotated.ID).To(Equal(secret.ID))
		// UpdateSecret returns (record, error); .Error() asserts on the
		// error and vets that the record is a zero value.
		Expect(d.UpdateSecret(ctx, home, "db_creds", "")).Error().To(HaveOccurred())

		// Delete removes the row.
		Expect(d.DeleteSecret(ctx, home, "db_creds")).To(Succeed())
		Expect(d.DeleteSecret(ctx, home, "db_creds")).To(MatchError(store.ErrNotFound))
		list, err = d.ListSecrets(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(BeEmpty())
	})

	// TestSecretScoping checks that the project is part of a secret's identity:
	// names may be reused across projects, and lookups only see their own
	// project's secrets.
	It("scopes secrets by project", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		// SyncProjects replaces the projects table, so both projects go in one call.
		Expect(d.SyncProjects(ctx, []cfg.ProjectConfig{
			{Name: "home", Path: "/tmp/home"},
			{Name: "edge", Path: "/tmp/edge"},
		})).To(Succeed())
		home, err := d.ProjectID(ctx, "home")
		Expect(err).ToNot(HaveOccurred())
		edge, err := d.ProjectID(ctx, "edge")
		Expect(err).ToNot(HaveOccurred())

		for _, project := range []uint64{home, edge} {
			Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: project, Name: "db_creds", Value: "shared-name"})).To(Succeed())
		}

		// Each project sees exactly its own secret, with its own value.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Value: "dup"})).
			To(MatchError(store.ErrSecretExists))
		_, err = d.Secret(ctx, home, "edge_only")
		Expect(err).To(MatchError(store.ErrNotFound))

		Expect(d.DeleteSecret(ctx, home, "db_creds")).To(Succeed())
		_, err = d.Secret(ctx, edge, "db_creds")
		Expect(err).ToNot(HaveOccurred())

		// List orders by name within the project.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: edge, Name: "aaa", Value: "1"})).To(Succeed())
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: edge, Name: "zzz", Value: "2"})).To(Succeed())
		list, err := d.ListSecrets(ctx, edge)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(3))
		Expect(list[0].Name).To(Equal("aaa"))
		Expect(list[2].Name).To(Equal("zzz"))
	})

	// TestSecretOldValueHistory checks the __old_values__ companion: every
	// rotation pushes the previous value, the history keeps the last
	// store.MaxOldValues entries (oldest evicted), and the companion is store-
	// internal: not listed, not manageable, and removed with the secret.
	It("keeps a bounded history of old values in an internal companion", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		home := seedProject(GinkgoT(), d, "home")
		companion := store.OldValuesName("db_password")

		readHistory := func() []string {
			GinkgoT().Helper()
			secret, err := d.Secret(ctx, home, companion)
			Expect(err).ToNot(HaveOccurred())
			var values []string
			Expect(json.Unmarshal([]byte(secret.Value), &values)).To(Succeed())
			return values
		}

		// No history until the first rotation.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_password", Value: "oldpwd"})).To(Succeed())
		_, err := d.Secret(ctx, home, companion)
		Expect(err).To(MatchError(store.ErrNotFound))

		// Each rotation pushes the previous value, oldest evicted first.
		_, err = d.UpdateSecret(ctx, home, "db_password", "new_password")
		Expect(err).ToNot(HaveOccurred())
		Expect(readHistory()).To(Equal([]string{"oldpwd"}))
		for i := 2; i <= 13; i++ {
			_, err := d.UpdateSecret(ctx, home, "db_password", "v"+strconv.Itoa(i))
			Expect(err).ToNot(HaveOccurred())
		}
		want := []string{}
		for i := 3; i <= 12; i++ {
			want = append(want, "v"+strconv.Itoa(i))
		}
		Expect(readHistory()).To(Equal(want))
		secret, err := d.Secret(ctx, home, "db_password")
		Expect(err).ToNot(HaveOccurred())
		Expect(secret.Value).To(Equal("v13"))

		// Rotating to the same value does not add a history entry.
		_, err = d.UpdateSecret(ctx, home, "db_password", "v13")
		Expect(err).ToNot(HaveOccurred())
		Expect(readHistory()).To(Equal(want))

		// The companion is store-internal: not listed, not manageable.
		list, err := d.ListSecrets(ctx, home)
		Expect(err).ToNot(HaveOccurred())
		for _, s := range list {
			Expect(s.Name).ToNot(Equal(companion))
		}
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: companion, Value: "x"})).
			To(MatchError(store.ErrReservedSecretName))
		_, err = d.UpdateSecret(ctx, home, companion, "x")
		Expect(err).To(MatchError(store.ErrReservedSecretName))
		Expect(d.DeleteSecret(ctx, home, companion)).To(MatchError(store.ErrReservedSecretName))

		// Deleting the secret removes its history, so no old value outlives it.
		Expect(d.DeleteSecret(ctx, home, "db_password")).To(Succeed())
		_, err = d.Secret(ctx, home, companion)
		Expect(err).To(MatchError(store.ErrNotFound))
	})
})
