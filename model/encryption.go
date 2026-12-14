package store

// encValue encrypts v for at-rest storage, or returns it unchanged when
// encryption is not enabled or the value is empty.
func (d *DB) encValue(v string) (string, error) {
	if d.cipher == nil || v == "" {
		return v, nil
	}
	return d.cipher.Encrypt(v)
}

// decValue decrypts v read from storage, or returns it unchanged when the
// store has no cipher (test stores). strangsible always writes sensitive values
// encrypted, so a non-empty value without the encrypted prefix is an error.
func (d *DB) decValue(v string) (string, error) {
	if d.cipher == nil || v == "" {
		return v, nil
	}
	return d.cipher.Decrypt(v)
}
