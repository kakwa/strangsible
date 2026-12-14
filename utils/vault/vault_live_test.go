// Live tests against a real Vault, exercising the same HTTP surface the
// server uses at runtime (AppRole login and KV v2 read). KV secrets are
// seeded directly over the wire (testutil.SeedKV), since the client is
// read-only. They are gated on the STRANGSIBLE_TEST_VAULT_* environment
// variables, set up by make start-deps or the CI vault service, and skip
// otherwise.
package vault_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/kakwa/strangsible/tests/testutil"
	"github.com/kakwa/strangsible/utils/vault"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("LiveVault", func() {
	It("round-trips a seeded KV secret and maps a missing path to ErrNotFound", func() {
		vc := testutil.VaultClient(GinkgoT())
		ctx := context.Background()
		path := fmt.Sprintf("projects/live-%d", os.Getpid())

		want := map[string]string{"alpha": "one", "beta": "two"}
		testutil.SeedKV(GinkgoT(), path, want)
		got, err := vc.ReadKV(ctx, path)
		Expect(err).ToNot(HaveOccurred())
		for k, v := range want {
			Expect(got[k]).To(Equal(v))
		}

		missing := fmt.Sprintf("projects/missing-%d", os.Getpid())
		_, err = vc.ReadKV(ctx, missing)
		Expect(errors.Is(err, vault.ErrNotFound)).To(BeTrue())
	})

	// The concurrent reads exercise the AppRole token cache; run with -race.
	It("serves concurrent reads from the cached AppRole token", func() {
		vc := testutil.VaultClient(GinkgoT())
		ctx := context.Background()
		path := fmt.Sprintf("projects/race-%d", os.Getpid())
		testutil.SeedKV(GinkgoT(), path, map[string]string{"x": "y"})
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := vc.ReadKV(ctx, path)
				Expect(err).ToNot(HaveOccurred())
			}()
		}
		wg.Wait()
	})
})
