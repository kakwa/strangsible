package store_test

import (
	"context"

	"github.com/kakwa/strangsible/auth"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("User store", func() {
	It("creates, looks up, lists and removes users", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		ctx := context.Background()
		users := d.Users()

		n, err := users.CountUsers(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(n).To(Equal(0))

		hash, err := auth.HashPassword("s3cret")
		Expect(err).ToNot(HaveOccurred())
		Expect(users.CreateUser(ctx, "alice", hash)).To(Succeed())
		Expect(users.CreateUser(ctx, "alice", hash)).To(HaveOccurred())
		Expect(users.CreateUser(ctx, "bob", hash)).To(Succeed())
		Expect(users.CreateUser(ctx, "  ", hash)).To(HaveOccurred())

		u, err := users.GetUser(ctx, "alice")
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Name).To(Equal("alice"))
		Expect(u.Hash).To(Equal(hash))
		Expect(auth.VerifyPassword(u.Hash, "s3cret")).To(BeTrue())
		_, err = users.GetUser(ctx, "nobody")
		Expect(err).To(MatchError(auth.ErrNotFound))

		usersList, err := users.ListUsers(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(usersList).To(HaveLen(2))
		Expect(usersList[0].Name).To(Equal("alice"))
		Expect(usersList[1].Name).To(Equal("bob"))
		n, err = users.CountUsers(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(n).To(Equal(2))

		Expect(users.RemoveUser(ctx, "alice")).To(Succeed())
		_, err = users.GetUser(ctx, "alice")
		Expect(err).To(MatchError(auth.ErrNotFound))
		Expect(users.RemoveUser(ctx, "alice")).To(MatchError(auth.ErrNotFound))
		n, err = users.CountUsers(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(n).To(Equal(1))

		// Leave the table empty so a server pointed at the test database does
		// not boot with a stray account (which would enable authentication).
		Expect(users.RemoveUser(ctx, "bob")).To(Succeed())
	})

	It("stores roles with the account and updates them", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		ctx := context.Background()
		users := d.Users()

		hash, err := auth.HashPassword("s3cret")
		Expect(err).ToNot(HaveOccurred())
		Expect(users.CreateUser(ctx, "alice", hash, "admin", "user")).To(Succeed())
		// Unknown role names are rejected at write time.
		Expect(users.CreateUser(ctx, "carol", hash, "root")).To(HaveOccurred())

		u, err := users.GetUser(ctx, "alice")
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Roles).To(Equal([]string{"admin", "user"}))

		// Updating the roles leaves the password alone.
		Expect(users.UpdateUser(ctx, "alice", "", []string{"viewer"})).To(Succeed())
		u, err = users.GetUser(ctx, "alice")
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Roles).To(Equal([]string{"viewer"}))
		Expect(u.Hash).To(Equal(hash))

		// Updating the password leaves the roles alone.
		newHash, err := auth.HashPassword("n3w-s3cret")
		Expect(err).ToNot(HaveOccurred())
		Expect(users.UpdateUser(ctx, "alice", newHash, nil)).To(Succeed())
		u, err = users.GetUser(ctx, "alice")
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Hash).To(Equal(newHash))
		Expect(auth.VerifyPassword(u.Hash, "n3w-s3cret")).To(BeTrue())
		Expect(u.Roles).To(Equal([]string{"viewer"}))

		// An empty slice clears the stored roles.
		Expect(users.UpdateUser(ctx, "alice", "", []string{})).To(Succeed())
		u, err = users.GetUser(ctx, "alice")
		Expect(err).ToNot(HaveOccurred())
		Expect(u.Roles).To(BeEmpty())

		// Unknown user and unknown role are rejected.
		Expect(users.UpdateUser(ctx, "nobody", "", nil)).To(MatchError(auth.ErrNotFound))
		Expect(users.UpdateUser(ctx, "alice", "", []string{"root"})).To(HaveOccurred())

		Expect(users.RemoveUser(ctx, "alice")).To(Succeed())
	})
})
