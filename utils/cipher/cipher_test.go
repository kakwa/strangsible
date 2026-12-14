package cipher

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCipher(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Cipher Suite")
}

func newTestCipher(t GinkgoTInterface) *Cipher {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate key: %v", err)
	}
	c, err := New(key)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	return c
}

var _ = Describe("New", func() {
	for _, size := range []int{16, 24, 32} {
		It("accepts a %d-byte key", func() {
			_, err := New(bytes.Repeat([]byte("k"), size))
			Expect(err).ToNot(HaveOccurred())
		})
	}

	It("rejects a 15-byte key", func() {
		_, err := New(make([]byte, 15))
		Expect(err).To(HaveOccurred())
	})

	It("builds an equivalent cipher from the base64 form of the key", func() {
		key := make([]byte, 32)
		_, err := rand.Read(key)
		Expect(err).ToNot(HaveOccurred())
		c, err := New(key)
		Expect(err).ToNot(HaveOccurred())
		b, err := NewFromBase64(base64.StdEncoding.EncodeToString(key))
		Expect(err).ToNot(HaveOccurred())
		v, err := c.Encrypt("value")
		Expect(err).ToNot(HaveOccurred())
		got, err := b.Decrypt(v)
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("value"))
	})

	It("rejects invalid base64 input", func() {
		_, err := NewFromBase64("!!!not-base64!!!")
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("Encrypt", func() {
	It("round trips a unicode secret behind the strangsible: prefix", func() {
		c := newTestCipher(GinkgoT())
		plain := "s3cr3t-password-with-unicode-€"
		enc, err := c.Encrypt(plain)
		Expect(err).ToNot(HaveOccurred())
		Expect(enc).To(HavePrefix("strangsible:"))
		Expect(enc).ToNot(Equal(plain))
		got, err := c.Decrypt(enc)
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal(plain))
	})

	It("uses a fresh nonce on every call", func() {
		c := newTestCipher(GinkgoT())
		a, err := c.Encrypt("value")
		Expect(err).ToNot(HaveOccurred())
		b, err := c.Encrypt("value")
		Expect(err).ToNot(HaveOccurred())
		Expect(a).ToNot(Equal(b))
	})

	It("passes empty values through unchanged", func() {
		c := newTestCipher(GinkgoT())
		enc, err := c.Encrypt("")
		Expect(err).ToNot(HaveOccurred())
		Expect(enc).To(BeEmpty())
	})
})

var _ = Describe("Decrypt", func() {
	It("passes empty values through unchanged", func() {
		c := newTestCipher(GinkgoT())
		got, err := c.Decrypt("")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(BeEmpty())
	})

	It("rejects a value without the encrypted prefix", func() {
		c := newTestCipher(GinkgoT())
		_, err := c.Decrypt("plaintext")
		Expect(err).To(MatchError(ErrNotEncrypted))
		Expect(c.Encrypted("plaintext")).To(BeFalse())
	})

	It("fails with the wrong key", func() {
		c := newTestCipher(GinkgoT())
		enc, err := c.Encrypt("value")
		Expect(err).ToNot(HaveOccurred())
		other := newTestCipher(GinkgoT())
		_, err = other.Decrypt(enc)
		Expect(err).To(MatchError(ErrDecrypt))
	})
})
