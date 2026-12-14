// Package cipher provides the symmetric at-rest encryption strangsible uses to
// protect secret values and SSH private keys stored in the database.
//
// Values are encrypted with AES-GCM using a key from server.yml. Every
// non-empty encrypted value carries a "strangsible:" prefix; Decrypt rejects
// values without it, since strangsible never stores sensitive material in
// clear.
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
// encrypted prefix. strangsible never stores sensitive values in clear, so such
// a value is not something this server wrote (for example a row from a
// database created before encryption was enabled).
var ErrNotEncrypted = errors.New(`cipher: value is not encrypted (missing "strangsible:" prefix)`)

// ErrDecrypt is returned when a value with the encrypted prefix cannot be
// decrypted, for example because the key changed or the row is corrupt.
var ErrDecrypt = errors.New("cipher: value is encrypted but could not be decrypted")

// Cipher encrypts and decrypts values with AES-GCM.
type Cipher struct {
	block cipher.Block
}

// New creates a Cipher from a raw 16, 24, or 32 byte key.
func New(key []byte) (*Cipher, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cipher: new AES cipher: %w", err)
	}
	return &Cipher{block: block}, nil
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
	gcm, err := cipher.NewGCM(c.block)
	if err != nil {
		return "", fmt.Errorf("cipher: new GCM: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("cipher: generate nonce: %w", err)
	}
	return prefix + base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(v), nil)), nil
}

// Decrypt restores a value produced by Encrypt. Empty values are returned
// unchanged; a non-empty value without the encrypted prefix is an error,
// since strangsible never stores sensitive values in clear.
func (c *Cipher) Decrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if !strings.HasPrefix(v, prefix) {
		return "", ErrNotEncrypted
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(prefix):])
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDecrypt, err)
	}
	gcm, err := cipher.NewGCM(c.block)
	if err != nil {
		return "", fmt.Errorf("cipher: new GCM: %w", err)
	}
	if len(raw) < gcm.NonceSize() {
		return "", ErrDecrypt
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

// Encrypted reports whether v is in the encrypted representation.
func (c *Cipher) Encrypted(v string) bool {
	return strings.HasPrefix(v, prefix)
}
