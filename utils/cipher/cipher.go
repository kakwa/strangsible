// Package cipher provides the symmetric at-rest AES-GCM encryption strangsible
// uses for secrets and SSH keys; encrypted values carry a "strangsible:" prefix.
package cipher

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// prefix marks an encrypted value. Plain values never carry it.
const prefix = "strangsible:"

// ErrNotEncrypted is returned by Decrypt for a non-empty value without the
// encrypted prefix: strangsible never stores clear values, so it is not ours.
var ErrNotEncrypted = errors.New(`cipher: value is not encrypted (missing "strangsible:" prefix)`)

// ErrDecrypt is returned when a value with the encrypted prefix cannot be
// decrypted, for example because the key changed or the row is corrupt.
var ErrDecrypt = errors.New("cipher: value is encrypted but could not be decrypted")

// Cipher encrypts and decrypts values with AES-GCM.
type Cipher struct {
	aead cipher.AEAD
}

// New creates a Cipher from a raw 16, 24, or 32 byte key.
func New(key []byte) (*Cipher, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cipher: new AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cipher: new GCM: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

// NewFromBase64 decodes a standard base64 key and creates a Cipher.
func NewFromBase64(key string) (*Cipher, error) {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return nil, fmt.Errorf("cipher: decode key: %w", err)
	}
	return New(raw)
}

// Encrypt returns the encrypted representation of v. Empty values are
// returned unchanged: they carry no material to protect.
func (c *Cipher) Encrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("cipher: generate nonce: %w", err)
	}
	return prefix + base64.StdEncoding.EncodeToString(c.aead.Seal(nonce, nonce, []byte(v), nil)), nil
}

// Decrypt restores a value produced by Encrypt. Empty values pass through;
// a non-empty value without the encrypted prefix is an error.
func (c *Cipher) Decrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	body, ok := strings.CutPrefix(v, prefix)
	if !ok {
		return "", ErrNotEncrypted
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDecrypt, err)
	}
	if len(raw) < c.aead.NonceSize() {
		return "", ErrDecrypt
	}
	plain, err := c.aead.Open(nil, raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():], nil)
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}
