"""Ansible action plugin that runs synchronize over the strangsible SSH bridge.

This overrides ``ansible.posix.synchronize``. Instead of exec'ing the ``rsync``
and ``ssh`` binaries, it performs the transfer natively: it computes the rsync
flag set (mirroring the stock module) and hands it to the Go process over the
bridge, which drives the gokrazy/rsync client locally and the system rsync on
the remote host. Only the summary (changed plus created/deleted/modified/
metadata counters) crosses back.
"""

from __future__ import annotations

import base64
import builtins
import fcntl
import json
import os
from typing import Any

from ansible.errors import AnsibleConnectionFailure, AnsibleError
from ansible.plugins.action import ActionBase
from ansible.module_utils.parsing.convert_bool import boolean


DOCUMENTATION = """
    name: synchronize
    short_description: Wrapper around rsync (native, no rsync/ssh exec)
    description:
        - Runs rsync via the strangsible Go process instead of forking binaries.
    author: strangsible
"""

_BRIDGE: _Bridge | None = None


class _Bridge:
    """Minimal JSON-lines client for the strangsible SSH bridge.

    Deliberately mirrors the connection plugin's implementation: the lock path
    is opened fresh so ``flock`` serializes requests across forked workers.
    """

    def __init__(self) -> None:
        fds = getattr(builtins, "_strangsible_ssh_fds", None)
        if not fds:
            raise AnsibleError("strangsible SSH bridge is not initialized")

        self._req = os.fdopen(fds["req"], "wb", buffering=0)
        self._resp = os.fdopen(fds["resp"], "rb", buffering=0)
        self._lock = open(fds["lock_path"], "rb", buffering=0)

    def call(self, op: str, **params: Any) -> dict[str, Any]:
        payload = {"id": os.getpid(), "op": op, **params}
        fcntl.flock(self._lock.fileno(), fcntl.LOCK_EX)
        try:
            self._req.write((json.dumps(payload) + "\n").encode("utf-8"))
            line = self._resp.readline()
            if not line:
                raise AnsibleError("strangsible SSH bridge closed unexpectedly")
            result = json.loads(line)
            if not result.get("ok"):
                raise AnsibleConnectionFailure(result.get("error", "SSH request failed"))
            parsed = result.get("result")
            return json.loads(parsed) if isinstance(parsed, str) else (parsed or {})
        finally:
            fcntl.flock(self._lock.fileno(), fcntl.LOCK_UN)


def _bridge() -> _Bridge:
    global _BRIDGE
    if _BRIDGE is None:
        _BRIDGE = _Bridge()
    return _BRIDGE


# rsync long/short flags the gokrazy parser accepts. Anything else produced by
# the stock module (compress, existing, copy-links, delay-updates, timeout,
# rsh, rsync-path, out-format, link-dest) is dropped here.
_SUPPORTED = {
    "a", "r", "d", "p", "t", "o", "g", "l", "n", "I", "u", "S", "H", "D", "O",
    "archive",
    "recursive", "no-recursive", "no-r",
    "dirs", "no-dirs", "no-d",
    "perms", "no-perms", "no-p",
    "times", "no-times", "no-t",
    "omit-dir-times", "no-omit-dir-times", "no-O",
    "owner", "no-owner", "no-o",
    "group", "no-group", "no-g",
    "devices", "no-devices",
    "specials", "no-specials",
    "links", "no-links", "no-l",
    "hard-links", "no-hard-links", "no-H",
    "ignore-times", "size-only", "update",
    "sparse", "no-sparse", "no-S",
    "delete", "delete-excluded", "force", "no-force",
    "filter", "exclude", "include",
    "checksum", "partial", "dry-run",
}

# Flags that take a separate value token when not given as --flag=value.
_TAKES_VALUE = {"filter", "exclude", "include"}


def _flag_name(token: str) -> str:
    t = token
    if t.startswith("--"):
        name = t[2:]
    elif t.startswith("-"):
        name = t[1:]
    else:
        name = t
    return name.split("=", 1)[0]


class ActionModule(ActionBase):
    TRANSFERS_FILES = True

    def _get_absolute_path(self, path: str) -> str:
        original = path
        # Only resolve local relative paths; leave remote/user@host:/abs URLs.
        if ":" in path or path.startswith("/"):
            return path
        if self._task._role is not None:
            path = self._loader.path_dwim_relative(self._task._role._role_path, "files", path)
        else:
            path = self._loader.path_dwim_relative(self._loader.get_basedir(), "files", path)
        if original and original[-1] == "/" and path[-1] != "/":
            # Preserve a trailing slash (rsync src/ semantics).
            path += "/"
        return path

    def _build_rsync_args(self, args: dict[str, Any], check_mode: bool) -> list[str]:
        """Mirror the stock module's command construction, keeping only the
        flags the gokrazy parser understands."""
        archive = boolean(args.get("archive", True), strict=False)
        recursive = args.get("recursive")
        links = args.get("links")
        perms = args.get("perms")
        times = args.get("times")
        owner = args.get("owner")
        group = args.get("group")

        flags: list[str] = []
        if check_mode:
            flags.append("--dry-run")
        if boolean(args.get("delete", False), strict=False):
            flags.append("--delete")  # stock uses --delete-after; gkr has --delete
        if boolean(args.get("checksum", False), strict=False):
            flags.append("--checksum")
        if archive:
            flags.append("--archive")
            if recursive is False:
                flags.append("--no-recursive")
            if links is False:
                flags.append("--no-links")
            if perms is False:
                flags.append("--no-perms")
            if times is False:
                flags.append("--no-times")
            if owner is False:
                flags.append("--no-owner")
            if group is False:
                flags.append("--no-group")
        else:
            if recursive is True:
                flags.append("--recursive")
            if links is True:
                flags.append("--links")
            if perms is True:
                flags.append("--perms")
            if times is True:
                flags.append("--times")
            if owner is True:
                flags.append("--owner")
            if group is True:
                flags.append("--group")
        if boolean(args.get("dirs", False), strict=False):
            flags.append("--dirs")

        # User-supplied options: keep the supported ones (and their values).
        rsync_opts = args.get("rsync_opts") or []
        if isinstance(rsync_opts, str):
            rsync_opts = rsync_opts.split(",")
        for i, tok in enumerate(rsync_opts):
            name = _flag_name(tok)
            if name not in _SUPPORTED:
                continue
            flags.append(tok)
            if "=" not in tok and name in _TAKES_VALUE and i + 1 < len(rsync_opts):
                flags.append(rsync_opts[i + 1])
                i += 1

        if boolean(args.get("partial", False), strict=False):
            flags.append("--partial")
        return flags

    def _do_rsync(
        self,
        args: list[str],
        local_path: str,
        remote_path: str,
        sender: bool,
        rsync_path: str,
    ) -> dict[str, Any]:
        endpoint = self._connection._endpoint()
        result = _bridge().call(
            "rsync",
            endpoint=endpoint,
            args=args,
            local_path=local_path,
            remote_path=remote_path,
            sender=sender,
            rsync_path=rsync_path,
        )
        stderr = base64.b64decode(result.get("stderr", ""))
        stderr_text = stderr.decode("utf-8", "replace")
        created = int(result.get("files_created", 0))
        deleted = int(result.get("files_deleted", result.get("deletions", 0)))
        modified = int(result.get("files_modified", 0))
        metadata = int(result.get("metadata_modified", 0))
        summary = result.get("summary") or (
            "+add %d files -removed %d files ~modified %d files ~perms %d files"
            % (created, deleted, modified, metadata)
        )
        msg = summary
        if stderr_text:
            msg = "%s\n%s" % (summary, stderr_text)
        return {
            "changed": bool(result.get("changed", False)),
            "rc": int(result.get("return_code", 0)),
            "files": int(result.get("files", created + modified)),
            "deletions": deleted,
            "files_created": created,
            "files_deleted": deleted,
            "files_modified": modified,
            "metadata_modified": metadata,
            "summary": summary,
            # A prepared diff surfaces the same summary in --diff output and
            # in strangsible's per-task details, even when rsync has no file diff.
            "diff": {"prepared": summary},
            "msg": msg,
            "stdout": "",
            "stderr": stderr_text,
        }

    def run(self, tmp: str | None = None, task_vars: dict[str, Any] | None = None) -> dict[str, Any]:
        if task_vars is None:
            task_vars = dict()
        _tmp_args = self._task.args.copy()

        result = super(ActionModule, self).run(tmp, task_vars)

        # Only the strangsible/ssh transports are supported: the transfer is driven
        # natively by the Go process, so no other transport can be emulated.
        transport = self._connection.transport
        if transport not in ("strangsible_ssh", "ssh", "paramiko"):
            result.update(failed=True, msg=(
                "synchronize via strangsible requires the strangsible_ssh transport; got %s" % transport))
            return result

        mode = _tmp_args.get("mode", "push")
        if mode not in ("push", "pull"):
            result.update(failed=True, msg="synchronize mode must be push or pull")
            return result

        src = _tmp_args.get("src")
        dest = _tmp_args.get("dest")
        if src is None or dest is None:
            result.update(failed=True, msg="synchronize requires both src and dest parameters are set")
            return result

        # rsync_path: honor an explicit parameter, else derive privilege
        # escalation from become (the stock module does this for sudo).
        rsync_path = _tmp_args.get("rsync_path")
        if not rsync_path and self._play_context.become:
            if self._play_context.become_method == "sudo":
                if self._play_context.become_user:
                    rsync_path = "sudo -u %s rsync" % self._play_context.become_user
                else:
                    rsync_path = "sudo rsync"
        if not rsync_path:
            rsync_path = "rsync"

        # The remote endpoint (host/user/port) comes from the connection, not
        # from the src/dest strings: in push, src is a local path and dest the
        # remote path; in pull the roles are swapped.
        if mode == "push":
            local_path = self._get_absolute_path(src)
            remote_path = dest
            sender = True
        else:
            local_path = self._get_absolute_path(dest)
            remote_path = src
            sender = False

        args = self._build_rsync_args(_tmp_args, bool(self._task.check_mode))

        # Escalation is carried by rsync_path; the module must not become.
        self._play_context.become = False

        try:
            result.update(self._do_rsync(args, local_path, remote_path, sender, rsync_path))
        except AnsibleConnectionFailure as e:
            result.update(failed=True, msg=str(e))
        except AnsibleError as e:
            result.update(failed=True, msg=str(e))
        return result
