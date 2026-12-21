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

		// Add stores the value list and fills the timestamps.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Values: []string{"hunter2"}})).To(Succeed())
		secret, err := d.Secret(ctx, home, "db_creds")
		Expect(err).ToNot(HaveOccurred())
		Expect(secret.Values).To(Equal([]string{"hunter2"}))
		Expect(secret.UpdatedAt).ToNot(BeZero())

		// A duplicate name within the same project fails; validation rejects a
		// missing project or an empty value list.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Values: []string{"other"}})).
			To(MatchError(store.ErrSecretExists))
		Expect(d.AddSecret(ctx, store.SecretRecord{Name: "x", Values: []string{"v"}})).To(HaveOccurred())
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "x"})).To(HaveOccurred())

		// Unknown secrets are ErrNotFound.
		_, err = d.Secret(ctx, home, "nope")
		Expect(err).To(MatchError(store.ErrNotFound))
		_, err = d.UpdateSecret(ctx, home, "nope", nil, []string{"v"})
		Expect(err).To(MatchError(store.ErrNotFound), "vets that the record is a zero value")
		Expect(d.DeleteSecret(ctx, home, "nope")).To(MatchError(store.ErrNotFound))

		// Update appends the new value after the current one and refreshes
		// the timestamp.
		rotated, err := d.UpdateSecret(ctx, home, "db_creds", nil, []string{"s3cr3t-v2"})
		Expect(err).ToNot(HaveOccurred())
		Expect(rotated.Values).To(Equal([]string{"hunter2", "s3cr3t-v2"}))
		Expect(rotated.ID).To(Equal(secret.ID))
		// UpdateSecret returns (record, error); .Error() asserts on the
		// error and vets that the record is a zero value.
		Expect(d.UpdateSecret(ctx, home, "db_creds", nil, nil)).Error().To(HaveOccurred())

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
			Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: project, Name: "db_creds", Values: []string{"shared-name"}})).To(Succeed())
		}

		// Each project sees exactly its own secret, with its own value.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_creds", Values: []string{"dup"}})).
			To(MatchError(store.ErrSecretExists))
		_, err = d.Secret(ctx, home, "edge_only")
		Expect(err).To(MatchError(store.ErrNotFound))

		Expect(d.DeleteSecret(ctx, home, "db_creds")).To(Succeed())
		_, err = d.Secret(ctx, edge, "db_creds")
		Expect(err).ToNot(HaveOccurred())

		// List orders by name within the project.
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: edge, Name: "aaa", Values: []string{"1"}})).To(Succeed())
		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: edge, Name: "zzz", Values: []string{"2"}})).To(Succeed())
		list, err := d.ListSecrets(ctx, edge)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(3))
		Expect(list[0].Name).To(Equal("aaa"))
		Expect(list[2].Name).To(Equal("zzz"))
	})

	// TestSecretValueHistory checks the inline value list: every rotation
	// appends the new value after the current one, repeating the current value
	// does not grow the list, and the list keeps the last
	// store.MaxSecretValues entries (oldest evicted first). Settings round-trip
	// as jsonb and are replaced only when the update supplies them.
	It("keeps a bounded inline history of values", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		home := seedProject(GinkgoT(), d, "home")

		readValues := func() []string {
			GinkgoT().Helper()
			secret, err := d.Secret(ctx, home, "db_password")
			Expect(err).ToNot(HaveOccurred())
			return secret.Values
		}

		Expect(d.AddSecret(ctx, store.SecretRecord{ProjectID: home, Name: "db_password", Values: []string{"oldpwd"}})).To(Succeed())
		Expect(readValues()).To(Equal([]string{"oldpwd"}))

		// Each rotation appends the new value after the current one.
		_, err := d.UpdateSecret(ctx, home, "db_password", nil, []string{"new_password"})
		Expect(err).ToNot(HaveOccurred())
		Expect(readValues()).To(Equal([]string{"oldpwd", "new_password"}))

		// Rotating to the value that is already current does not grow the list.
		_, err = d.UpdateSecret(ctx, home, "db_password", nil, []string{"new_password"})
		Expect(err).ToNot(HaveOccurred())
		Expect(readValues()).To(Equal([]string{"oldpwd", "new_password"}))

		// The list keeps the last MaxSecretValues values, oldest evicted first.
		for i := 2; i <= 13; i++ {
			_, err := d.UpdateSecret(ctx, home, "db_password", nil, []string{"v" + strconv.Itoa(i)})
			Expect(err).ToNot(HaveOccurred())
		}
		secret, err := d.Secret(ctx, home, "db_password")
		Expect(err).ToNot(HaveOccurred())
		Expect(secret.Values).To(HaveLen(store.MaxSecretValues))
		want := []string{}
		for i := 4; i <= 13; i++ {
			want = append(want, "v"+strconv.Itoa(i))
		}
		Expect(secret.Values).To(Equal(want))

		// Deleting the secret removes its whole history with it.
		Expect(d.DeleteSecret(ctx, home, "db_password")).To(Succeed())
		_, err = d.Secret(ctx, home, "db_password")
		Expect(err).To(MatchError(store.ErrNotFound))
	})

	It("round-trips settings as jsonb", func() {
		ctx := context.Background()
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		home := seedProject(GinkgoT(), d, "home")
		Expect(d.AddSecret(ctx, store.SecretRecord{
			ProjectID: home, Name: "cfg", Values: []string{"v"},
			Settings: []byte(`{"owner":"team-db"}`),
		})).To(Succeed())

		// jsonb normalizes the document (spacing, key order), so the
		// assertions compare parsed JSON rather than the stored bytes.
		settingsOf := func() map[string]any {
			GinkgoT().Helper()
			secret, err := d.Secret(ctx, home, "cfg")
			Expect(err).ToNot(HaveOccurred())
			var got map[string]any
			Expect(json.Unmarshal(secret.Settings, &got)).To(Succeed())
			return got
		}
		Expect(settingsOf()).To(Equal(map[string]any{"owner": "team-db"}))

		// A rotation without settings leaves them untouched.
		_, err := d.UpdateSecret(ctx, home, "cfg", nil, []string{"v2"})
		Expect(err).ToNot(HaveOccurred())
		Expect(settingsOf()).To(Equal(map[string]any{"owner": "team-db"}))

		// A rotation that carries settings replaces them.
		_, err = d.UpdateSecret(ctx, home, "cfg", []byte(`{"owner":"other"}`), []string{"v3"})
		Expect(err).ToNot(HaveOccurred())
		Expect(settingsOf()).To(Equal(map[string]any{"owner": "other"}))

		secret, err := d.Secret(ctx, home, "cfg")
		Expect(err).ToNot(HaveOccurred())
		Expect(secret.Values).To(Equal([]string{"v", "v2", "v3"}))
	})
})
