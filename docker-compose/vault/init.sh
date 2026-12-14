#!/bin/sh
# Configure the dev Vault before the server starts (see docker-compose.yml).
# Dev mode is already initialized with the root token "root".
set -eu

export VAULT_ADDR="${VAULT_ADDR:-http://127.0.0.1:8200}"
export VAULT_TOKEN="${VAULT_TOKEN:-root}"

i=0
until vault status >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -ge 30 ]; then
    echo "vault did not come up" >&2
    exit 1
  fi
  sleep 1
done

# Policy for the strangsible AppRole: the project secrets under the KV v2 mount
# and user-certificate signing through the SSH secrets engine. The KV write
# capabilities are for the integration tests, which seed KV entries;
# strangsible itself only reads.
vault policy write strangsible - <<'EOF'
path "secret/data/projects/*" {
  capabilities = ["create", "read", "update"]
}
path "ssh/sign/*" {
  capabilities = ["create", "read", "update"]
}
EOF

# Dev mode pre-mounts a kv engine at secret/ and pre-enables the approle
# auth method, so disable them first for a deterministic setup.
vault secrets disable secret 2>/dev/null || true
vault secrets enable -path=secret kv-v2
vault secrets enable -path=ssh ssh

# CA configuration and a certificate role for the strangsible SSH provider.
# key_type=ca, allow_user_certificates and allow_user_key_ids are required for
# user-certificate signing; allowed_users lists the node users the certificates
# may be issued for (the simulated nodes use "abc").
vault write -f ssh/config/ca generate_signing_key=true key_type=ecdsa-sha2-nistp256 >/dev/null
vault write ssh/roles/strangsible \
  key_type=ca allow_user_certificates=true allow_user_key_ids=true \
  allowed_users=abc ttl=30m max_ttl=24h

vault auth disable approle 2>/dev/null || true
vault auth enable approle
vault write auth/approle/role/strangsible \
  token_ttl=1h token_max_ttl=2h \
  token_policies=strangsible

# A seeded demo secret, ready to be referenced by a vault-type secret
# (point its path at projects/demo and read its keys).
vault kv put secret/projects/demo \
  db_password='demo-db-password' \
  ssh_password='demo-ssh-password'

ROLE_ID=$(vault read -field=role_id auth/approle/role/strangsible/role-id)
SECRET_ID=$(vault write -field=secret_id -f auth/approle/role/strangsible/secret-id)
echo "vault ready: role_id=${ROLE_ID}"
echo "vault ready: secret_id=${SECRET_ID}"
