---
id: reference-ssh
title: 'SSH reference'
---

# SSH reference

The `strangle_ssh` transport options and host-key policies; for the setups,
see the [SSH overview](./106-howto-ssh.md) and
[SSH host keys](./106-howto-ssh-host-keys.md).

`strangle.yml` comes from (possibly semi-trusted) Ansible repositories, so it
never names a file path for authentication or host-key verification. It
references auth mechanisms by the labels the administrator declares in the
project's `project.yml` (`ssh_keys`, `ssh_certificates` and `ssh_host_keys`);
unknown labels fail the config load. See the
[project.yml reference](./203-reference-project-yml.md) for the declarations.

## SSH options

| Parameter         | Default        | Example     | Description                                                                                                     |
| ----------------- | -------------- | ----------- | --------------------------------------------------------------------------------------------------------------- |
| `user`            | `options.user` | `deploy`    | Fallback user.                                                                                                  |
| `port`            | `22`           | `2222`      | Fallback port.                                                                                                  |
| `private_key`     | —              | `deploy`    | Name of an `ssh_keys` entry in `project.yml`; selects the static signer (and certificate subject).             |
| `use_agent`       | `false`        | `true`      | Use `SSH_AUTH_SOCK` keys.                                                                                       |
| `password`        | —              | `<password>` | Password authentication fallback (discouraged).                                                                |
| `host_key_policy` | `api`          | `ca`        | `api`, `known_hosts`, `ca`, `auto` or `insecure`.                                                              |
| `host_key`        | —              | `lab`       | Name of an `ssh_host_keys` entry in `project.yml`; required by the `known_hosts` and `ca` policies only.       |
| `certificate`     | —              | `lab`       | Name of an`ssh_certificates` entry in `project.yml`; enables short-lived user certificates.                    |

## Example

An exhaustive sample `strangle.yml` showing every SSH transport option. `options.ssh`
can be set at the project level and overridden per playbook under `playbooks[].options.ssh`:

```yaml
# strangle.yml — labels only; the mechanisms live in project.yml
options:
  ssh:
    # -- Authentication ------------------------------------------------------
    # Static key: the name of an ssh_keys entry in project.yml (used when no
    # certificate is configured).
    private_key: deploy
    use_agent: false # true: use keys from SSH_AUTH_SOCK
    password: '<password>' # password fallback; discouraged, prefer keys/certificates

    # -- Connection defaults -------------------------------------------------
    user: deploy # fallback SSH user
    port: 22 # fallback SSH port

    # -- Host-key verification -----------------------------------------------
    host_key_policy: ca # api | known_hosts | ca | auto | insecure
    # The name of an ssh_host_keys entry in project.yml; the known_hosts and
    # ca policies read their verification material from it.
    host_key: lab

    # -- Short-lived user certificates ---------------------------------------
    # The name of an ssh_certificates entry in project.yml; strangle issues a
    # short-lived certificate on dial instead of sending the static key.
    certificate: lab

playbooks:
  - name: base
    playbook: site.yml
    inventory: inventory/hosts.yml
    options:
      ssh:
        # Per-playbook overrides merge over the project defaults above.
        host_key_policy: known_hosts
        host_key: strict
```

The matching declarations in `project.yml`:

```yaml
# project.yml — administrator-controlled; paths resolve against project.yml
projects:
  - name: base
    path: ./base
    ssh_keys:
      - name: deploy
        private_key_file: /run/secrets/ssh/id_ed25519
    ssh_host_keys:
      - name: lab
        known_hosts_file: /etc/strangle/known_hosts # known_hosts policy
        ca_files: # ca policy (CA public keys, authorized_keys format)
          - /run/secrets/ssh_host_ca.pub
      - name: strict
        known_hosts_file: /run/secrets/ssh/known_hosts
    ssh_certificates:
      - name: lab
        backend: internal # internal | vault
        ttl: 15m
        principals:
          - deploy
          - infra
        key_id_prefix: strangle
        # Backend A: sign locally with a CA private key.
        internal:
          ca_key_file: /run/secrets/ssh/user_ca
        # Backend B: sign with Vault's SSH secrets engine.
        # vault:
        #   addr: https://vault.example.com:8200
        #   namespace: admin               # optional Vault namespace
        #   mount: ssh-client-signer       # secrets engine mount
        #   role: deployer
        #   auth_mount: approle            # auth method mount
        #   role_id_file: /run/secrets/vault/role_id    # preferred over role_id
        #   secret_id_file: /run/secrets/vault/secret_id # preferred over secret_id
        #   ca_cert_file: /etc/ssl/certs/vault-ca.pem   # optional TLS CA for Vault
```

Notes:

- `enabled` is accepted but ignored: every playbook always runs through the
  `strangle_ssh` connection.
- Use either a static key (`private_key`/`use_agent`/`password`) or a
  `certificate` label, not both. A certificate needs `private_key`: the
  referenced key must be file-backed (a `private_key_file` declaration).
- File paths in `strangle.yml` are rejected outright (strict decoding), and
  unknown labels fail the load, so a typo or a hostile repository cannot point
  strangle at arbitrary server paths.

## Host-key policies

| Policy          | Behavior                                                                            |
| --------------- | ----------------------------------------------------------------------------------- |
| `api` (default) | Unknown keys become pending and block the connection; changed keys are rejected.    |
| `known_hosts`   | Strict check against the `known_hosts_file` of the referenced `ssh_host_keys` entry. |
| `ca`            | Trust host certificates signed by the `ca_files` of the referenced entry.            |
| `auto`          | Trust the first key, reject later changes.                                          |
| `insecure`      | Accept anything; development only.                                                  |

The `known_hosts` and `ca` policies require `host_key`; the other policies
reject it.
