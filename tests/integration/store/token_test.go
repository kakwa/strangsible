package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Token store", func() {
	It("creates, looks up, lists and removes tokens", func() {
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()

		ctx := context.Background()
		tokens := d.Tokens()
		const owner, name = "admin", "ci"

		raw, tok, err := tokens.Create(ctx, owner, name, 0)
		Expect(err).ToNot(HaveOccurred())
		Expect(raw).To(HavePrefix(auth.UserTokenPrefix))
		Expect(len(raw)).To(Equal(len(auth.UserTokenPrefix) + 2*auth.TokenRandomSize))
		Expect(tok.Owner).To(Equal(owner))
		Expect(tok.Name).To(Equal(name))
		Expect(tok.Prefix).To(Equal(raw[:len(auth.UserTokenPrefix)+8]))

		_, _, err = tokens.Create(ctx, owner, name, 0)
		Expect(err).To(HaveOccurred())
		_, _, err = tokens.Create(ctx, owner, "  ", 0)
		Expect(err).To(HaveOccurred())
		_, _, err = tokens.Create(ctx, "other", "other-"+name, 0)
		Expect(err).ToNot(HaveOccurred())

		got, err := tokens.Lookup(ctx, raw)
		Expect(err).ToNot(HaveOccurred())
		Expect(got.Name).To(Equal(name))
		Expect(got.Prefix).To(Equal(tok.Prefix))
		Expect(got.Owner).To(Equal(owner))
		Expect(got.LastUsedAt).ToNot(BeNil())
		_, err = tokens.Lookup(ctx, auth.UserTokenPrefix+"0123456789012345678901234567890123456789")
		Expect(err).To(MatchError(auth.ErrNotFound))

		list, err := tokens.List(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(1))
		Expect(list[0].Name).To(Equal(name))
		// A different owner (and the ownerless bucket) sees no tokens.
		list, err = tokens.List(ctx, "other")
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(1))
		Expect(list[0].Owner).To(Equal("other"))
		list, err = tokens.List(ctx, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(BeEmpty())

		// The raw value must not be stored anywhere in the table.
		var hash string
		Expect(testutil.SQLDB(GinkgoT(), dsn).QueryRowContext(ctx,
			`SELECT token_hash FROM api_tokens
			 WHERE owner = $1 AND name = $2`,
			owner, name).Scan(&hash)).To(Succeed())
		Expect(strings.Contains(hash, auth.UserTokenPrefix)).To(BeFalse())
		Expect(hash).To(HaveLen(64))

		// Removing with a different owner must not delete the token.
		Expect(tokens.Remove(ctx, "other", name)).To(MatchError(auth.ErrNotFound))
		list, err = tokens.List(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(1))

		Expect(tokens.Remove(ctx, owner, name)).To(Succeed())
		Expect(tokens.Remove(ctx, owner, name)).To(MatchError(auth.ErrNotFound))
	})

	It("expires tokens after their ttl and hides them from lookups and lists", func() {
		d, dsn := openTestDB(GinkgoT())
		defer d.Close()

		ctx := context.Background()
		tokens := d.Tokens()
		const owner, name = "admin", "short"

		raw, tok, err := tokens.Create(ctx, owner, name, time.Minute)
		Expect(err).ToNot(HaveOccurred())
		Expect(tok.Expires).ToNot(BeNil())
		_, err = tokens.Lookup(ctx, raw)
		Expect(err).ToNot(HaveOccurred())

		// Force the expiry into the past.
		_, err = testutil.SQLDB(GinkgoT(), dsn).ExecContext(ctx,
			`UPDATE api_tokens SET expires_at = $1
			 WHERE owner = $2 AND name = $3`,
			time.Now().Add(-time.Minute), owner, name)
		Expect(err).ToNot(HaveOccurred())
		_, err = tokens.Lookup(ctx, raw)
		Expect(err).To(MatchError(auth.ErrNotFound))
		list, err := tokens.List(ctx, owner)
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(BeEmpty())
	})

	// TestTokenStoreScoping checks that the owner is part of a token's
	// identity: names may be reused across owners, lists select only the
	// owner's tokens, and removal requires the exact owner.
	It("scopes tokens by owner", func() {
		d, _ := openTestDB(GinkgoT())
		defer d.Close()

		ctx := context.Background()
		tokens := d.Tokens()
		const name = "ci"
		owners := []string{"admin", "other", ""}
		raws := make(map[string]string, len(owners))
		for _, owner := range owners {
			raw, tok, err := tokens.Create(ctx, owner, name, 0)
			Expect(err).ToNot(HaveOccurred())
			Expect(tok.Owner).To(Equal(owner))
			Expect(tok.Name).To(Equal(name))
			// The owner is the caller's own identity and is never serialized
			// into the API response.
			b, err := json.Marshal(tok)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(b)).ToNot(ContainSubstring(`"owner"`))
			Expect(string(b)).To(ContainSubstring(`"name":"` + name + `"`))
			raws[owner] = raw
		}

		lookup, err := tokens.Lookup(ctx, raws["admin"])
		Expect(err).ToNot(HaveOccurred())
		Expect(lookup.Owner).To(Equal("admin"))

		// Each owner sees exactly its own token; unknown owners see none.
		for _, owner := range owners {
			list, err := tokens.List(ctx, owner)
			Expect(err).ToNot(HaveOccurred())
			Expect(list).To(HaveLen(1))
			Expect(list[0].Owner).To(Equal(owner))
			Expect(list[0].Name).To(Equal(name))
		}
		list, err := tokens.List(ctx, "none")
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(BeEmpty())

		// The owner is part of the token's identity: an unknown owner cannot
		// remove anything, and removing one owner's token leaves the other
		// owners' tokens in place.
		Expect(tokens.Remove(ctx, "none", name)).To(MatchError(auth.ErrNotFound))
		Expect(tokens.Remove(ctx, "admin", name)).To(Succeed())
		_, err = tokens.Lookup(ctx, raws["admin"])
		Expect(err).To(MatchError(auth.ErrNotFound))
		list, err = tokens.List(ctx, "other")
		Expect(err).ToNot(HaveOccurred())
		Expect(list).To(HaveLen(1))
		_, err = tokens.Lookup(ctx, raws[""])
		Expect(err).ToNot(HaveOccurred())
	})
})
