# Validating project

This is a small Ansible project that checks Landlock isolation from inside
a sandboxed worker. It is **not** enabled in `config/project.yml` by
default; add it as a project when you want to verify a sandbox deployment:

```yaml
projects:
  - name: home                       # an ordinary project
    path: /path/to/home
  - name: sandbox-validate
    path: /path/to/strangsible/tests/sandbox/validate
```

Sandboxing is enabled by default; if your `server.yml` turns it off, set it back on:

```yaml
sandbox:
  enabled: true
```

Then start the master with an absolute path to a file in *another*
project that the validating playbook must not be able to read:

```sh
STRANGSIBLE_VALIDATE_NEIGHBOR=/path/to/home/secrets.txt \
  strangsible-server serve -s config/server.yml -p config/project.yml
```

Wait for the scheduler to run the `isolation` playbook of `sandbox-validate`
(there is no HTTP endpoint to trigger a run). It asserts that:

- the validating project can read its own `secret.txt`;
- `STRANGSIBLE_VALIDATE_NEIGHBOR` is not readable;
- the project checkout cannot be written to;
- the worker's private scratch directory (`ANSIBLE_LOCAL_TEMP`) is writable.

If any assertion fails, the sandbox is not isolating projects as
expected. Check the master log for the "Landlock is not supported by this
kernel" warning: without Landlock the worker still runs, but no isolation is
enforced.

The same checks are exercised automatically by
`sandbox.TestLandlockIsolation` when the kernel supports Landlock.
