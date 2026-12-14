# LDAP test certificates

Throwaway certificates for the local integration stack's LDAPS endpoint
(port 1636 on the host, 636 in the container). They are mounted read-only
into the LDAP container at `/container/service/slapd/assets/certs` and
picked up by the osixia entrypoint because their names match the image's
defaults (`ldap.crt`, `ldap.key`, `ca.crt`).

| File       | Role                                                             |
| ---------- | ---------------------------------------------------------------- |
| `ca.crt`   | The test CA. The client trusts it via the LDAP client's `ca_file` setting (and `STRANGSIBLE_TEST_LDAP_CA_FILE` in tests). |
| `ldap.crt` | The full chain (server certificate + CA) that slapd serves.      |
| `ldap.key` | The server private key.                                          |

The server certificate is signed by `ca.crt` and carries SANs
`IP:127.0.0.1`, `DNS:localhost` and `DNS:strangsible-ldap`, so a client that
dials `ldaps://127.0.0.1:1636` with `ca.crt` as the trusted root verifies
the hostname and the chain. These credentials are for the local test stack
only — do not use them in a real deployment.

Regenerate (if ever needed):

```sh
openssl genrsa -out ca.key 2048
openssl req -x509 -new -key ca.key -days 3650 -subj "/CN=strangsible-test-ldap-ca/O=strangsible" -out ca.crt
openssl genrsa -out ldap.key 2048
openssl req -new -key ldap.key -subj "/CN=strangsible-ldap/O=strangsible" -out ldap.csr
printf '[alt]\nsubjectAltName = IP:127.0.0.1,DNS:localhost,DNS:strangsible-ldap\nbasicConstraints = CA:FALSE\n' > san.cnf
openssl x509 -req -in ldap.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 3650 -sha256 -extfile san.cnf -extensions alt -out server.crt
cat server.crt ca.crt > ldap.crt
rm -f ca.key ldap.csr san.cnf ca.srl server.crt
chmod 0644 ca.crt ldap.crt ldap.key
```
