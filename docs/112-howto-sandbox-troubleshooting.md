---
id: howto-sandbox-troubleshooting
title: 'Troubleshoot sandboxing'
---

# Troubleshoot sandboxing

Strangsible isolates each project in its own space, relying on
[Landlock](https://landlock.io/) Linux Kernel sandboxing applied per worker.

When a run fails because a file cannot be read, written or executed, you might need to adjust
the allowlist in `server.yml` with the parameters below.

| Parameter             | Default | Example                    | Description                                                                |
| --------------------- | ------- | -------------------------- | -------------------------------------------------------------------------- |
| `sandbox.enabled`     | `true`  | `false`                    | Enable Landlock worker isolation.                                          |
| `sandbox.read_allow`  | —       | `[/opt/roles]`             | Extra readable paths, including any `/etc` entries beyond the default set. |
| `sandbox.write_allow` | —       | `[/var/cache/strangsible]` | Extra writable paths.                                                      |
| `sandbox.exec_allow`  | —       | `[/usr/bin/pvesh]`         | Extra executable binaries.                                                 |

```yaml
sandbox:
  enabled: true
  read_allow:
    - /opt/roles # extra readable paths (also for /etc entries, e.g. /etc/machine-id)
  write_allow:
    - /var/cache/strangsible # extra writable paths; the checkout stays read-only
  exec_allow:
    - /usr/bin/pvesh # extra executable binaries
```

## Trace denials with auditd

To easy troubleshooting, you can install `auditd` and
follow its log while reproducing the failed run:

```shell
sudo apt install auditd
sudo tail -f /var/log/audit/audit.log
```

Kernel denials appear as a Landlock record
(or `type=UNKNOWN[1423]` on older auditd versions)
followed by the matching `SYSCALL` entry.

The relevant fields are:

- `blockers=`: the denied operation. `fs.execute` maps to
  `sandbox.exec_allow`, `fs.read_file` / `fs.read_dir` to
  `sandbox.read_allow`, and `fs.write_file` / `fs.make_*` / `fs.remove_*` to
  `sandbox.write_allow`.
- `path=`: the file or directory involved.
- `success=no exit=-13`: `EACCES` (permission denied). `syscall=59` is
  `execve`; `syscall=16` is `ioctl`.

### Example: executable denied

Some audit fields are elided below; the Landlock record names the executable
the kernel refused, and the syscall record shows the failed `execve`:

```text
type=UNKNOWN[1423] msg=audit(1797038015.533:43115): domain=122b36ec3 blockers=fs.execute path="/usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2" dev="dm-1" ino=11811243
type=SYSCALL msg=audit(1797038015.533:43115): arch=c000003e syscall=59 success=no exit=-13 ... comm="strangsible-server" exe="/usr/bin/strangsible-server" ... SYSCALL=execve
```

The corresponding Strangsible log names the command Ansible tried to run:

```json
{
  "level": "error",
  "msg": "playbook task applied",
  "project": "demo",
  "playbook": "demo",
  "task": "Gathering Facts",
  "hosts": [
    {
      "host": "localhost",
      "status": "failed",
      "error": "Task failed: [Errno 13] Permission denied: '/bin/sh'"
    }
  ]
}
```

Fix for local runs:

```yaml
sandbox:
  exec_allow:
    - /bin/sh
```
