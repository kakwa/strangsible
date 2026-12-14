#!/bin/sh
# Runs a test command with the integration environment in place.
#
# Usage: scripts/run-with-deps.sh [runtime] <command> [args...]
#
#   runtime  container runtime for the local dependency stack (podman or
#            docker); may be empty.
#
# Behaviour:
#   * If STRANGSIBLE_TEST_DSN and STRANGSIBLE_TEST_VAULT_ADDR are already set (for
#     example by CI, which starts the same compose stack itself), the command
#     is run as-is and nothing is started or stopped.
#   * Otherwise the environment is derived locally:
#       - PostgreSQL: a server reachable with trust auth as user "postgres"
#         on 127.0.0.1:5432 (for example the system postgres, or the compose
#         postgres if it is already up) is reused; otherwise the compose
#         stack's postgres is started.
#       - Vault: always the dev Vault of the compose stack
#         (docker-compose/docker-compose.yml), started if not already up.
#       - LDAP and Keycloak: always the compose stack's services, started if
#         not already up; the live authentication suites are pointed at them
#         through STRANGSIBLE_TEST_LDAP_URL, STRANGSIBLE_TEST_LDAP_CA_FILE and
#         STRANGSIBLE_TEST_KEYCLOAK_URL.
#     Services started by this script are stopped again when the command
#     finishes; pre-existing services are left running.
#   * If the environment is not set and no container runtime is available,
#     the command is run as-is: the integration suites skip themselves.
#
# The command's exit status is returned unchanged.

set -eu

runtime=${1:-}
if [ $# -gt 0 ]; then
    shift
fi
if [ $# -eq 0 ]; then
    echo "usage: $0 [runtime] <command> [args...]" >&2
    exit 2
fi

if [ -n "${STRANGSIBLE_TEST_DSN:-}" ] && [ -n "${STRANGSIBLE_TEST_VAULT_ADDR:-}" ]; then
    # Environment provided externally (e.g. CI); leave everything alone.
    exec "$@"
fi

if [ -z "$runtime" ]; then
    echo "run-with-deps: no container runtime available; integration suites will skip" >&2
    exec "$@"
fi

compose() {
    "$runtime" compose -f docker-compose/docker-compose.yml "$@"
}

vault_exec() {
    "$runtime" exec -e VAULT_ADDR=http://127.0.0.1:8200 -e VAULT_TOKEN=root \
        strangsible-vault vault "$@"
}

started_vault=0
started_postgres=0
started_ldap=0
started_keycloak=0
cleanup() {
    [ "$started_vault" -eq 1 ] && compose down vault >/dev/null 2>&1
    [ "$started_postgres" -eq 1 ] && compose down postgres >/dev/null 2>&1
    [ "$started_ldap" -eq 1 ] && compose down ldap >/dev/null 2>&1
    [ "$started_keycloak" -eq 1 ] && compose down keycloak >/dev/null 2>&1
    return 0
}
trap cleanup EXIT

# --- PostgreSQL ---------------------------------------------------------
# Reuse a locally reachable server (trust auth as "postgres", the same
# assumption the compose stack and CI make); start the compose postgres
# only when nothing answers on 127.0.0.1:5432.
use_stack_postgres=0
if ! command -v psql >/dev/null 2>&1 \
    || ! psql "host=127.0.0.1 port=5432 user=postgres dbname=postgres" -tAc 'select 1' >/dev/null 2>&1; then
    use_stack_postgres=1
fi

if [ "$use_stack_postgres" -eq 1 ]; then
    case "$(compose ps -q postgres 2>/dev/null | tr -d '[:space:]')" in
    '')
        started_postgres=1
        compose up -d --wait postgres
        ;;
    esac
fi

# --- Vault ---------------------------------------------------------------
# The dev Vault is stateless (in-memory) and always comes from the stack.
case "$(compose ps -q vault 2>/dev/null | tr -d '[:space:]')" in
'')
    started_vault=1
    compose up -d --wait vault
    ;;
esac

# --- LDAP ----------------------------------------------------------------
# The live LDAP suites (auth package, api login/ldap) run against the stack's
# directory, plain LDAP on 1389 and LDAPS on 1636.
case "$(compose ps -q ldap 2>/dev/null | tr -d '[:space:]')" in
'')
    started_ldap=1
    compose up -d --wait ldap
    ;;
esac

# --- Keycloak -------------------------------------------------------------
# The live OAuth2 suite (auth package) only checks provider reachability.
case "$(compose ps -q keycloak 2>/dev/null | tr -d '[:space:]')" in
'')
    started_keycloak=1
    compose up -d --wait keycloak
    ;;
esac

export STRANGSIBLE_TEST_DSN='postgres://postgres@127.0.0.1:5432/postgres'
export STRANGSIBLE_TEST_VAULT_ADDR='http://127.0.0.1:8200'
export STRANGSIBLE_TEST_VAULT_ROLE_ID="$(vault_exec read -field=role_id auth/approle/role/strangsible/role-id)"
export STRANGSIBLE_TEST_VAULT_SECRET_ID="$(vault_exec write -field=secret-id -f auth/approle/role/strangsible/secret-id)"
export STRANGSIBLE_TEST_LDAP_URL='ldap://127.0.0.1:1389'
export STRANGSIBLE_TEST_KEYCLOAK_URL='http://127.0.0.1:10443'

# The CA file is passed as an absolute path derived from this script's
# location: ginkgo -r runs each package from its own directory, so a
# CWD-relative path would break as soon as the test's working directory
# differs from the repository root.
ca_dir=$(CDPATH= cd -- "$(dirname -- "$0")/../docker-compose/ldap/certs" && pwd)
export STRANGSIBLE_TEST_LDAP_CA_FILE="$ca_dir/ca.crt"

"$@"
