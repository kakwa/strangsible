// Package sshkey parses SSH private keys, with or without a passphrase.
package sshkey

import "golang.org/x/crypto/ssh"

// Parse parses a PEM private key, using the passphrase when one is given.
func Parse(keyPEM, passphrase []byte) (ssh.Signer, error) {
	if len(passphrase) > 0 {
		return ssh.ParsePrivateKeyWithPassphrase(keyPEM, passphrase)
	}
	return ssh.ParsePrivateKey(keyPEM)
}
