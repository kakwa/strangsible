package store

import (
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("trimSecretValues", func() {
	It("keeps short lists untouched", func() {
		Expect(trimSecretValues([]string{"v1", "v2"})).To(Equal([]string{"v1", "v2"}))
	})

	It("evicts the oldest values beyond the bound", func() {
		values := make([]string, 0, 15)
		for i := 1; i <= 15; i++ {
			values = append(values, "v"+strconv.Itoa(i))
		}
		got := trimSecretValues(values)
		Expect(got).To(HaveLen(MaxSecretValues))
		// FIFO: the five oldest values were evicted, the newest last.
		Expect(got).To(Equal([]string{"v6", "v7", "v8", "v9", "v10", "v11", "v12", "v13", "v14", "v15"}))
	})

	It("handles an empty list", func() {
		Expect(trimSecretValues(nil)).To(BeEmpty())
	})
})
