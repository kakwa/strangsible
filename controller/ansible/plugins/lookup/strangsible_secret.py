"""Ansible lookup plugin that reads secrets from the strangsible secret store.

The plugin resolves one of three backends, in this order:

* External REST API — when ``STRANGSIBLE_URL`` is set, secrets are read (and
  optionally created) from ``<STRANGSIBLE_URL>/api/v1/projects/<project>/secrets``
  using the bearer token in ``STRANGSIBLE_TOKEN``. This is the dev-laptop case:
  point it at a remote strangsible server.
* Local YAML file — when ``STRANGSIBLE_LOCAL`` is truthy and no
  ``STRANGSIBLE_URL`` is set, secrets are read from a local YAML file (no server
  involved). The file path comes from the ``file`` lookup option or
  ``STRANGSIBLE_LOCAL_FILE``, defaulting to ``strangsible-secrets.yml``.
* Local REST API — the default when neither variable is set (running inside a
  strangsible worker): the base URL is ``STRANGSIBLE_LOCAL_URL``, which the
  worker derives from ``server.yml``'s listen address, and the bearer token is
  ``STRANGSIBLE_TOKEN``. Access control still applies: the token's owner needs
  the ``secret-manager`` or ``admin`` role.

The current value of a secret is its last stored value, matching how project
configuration renders ``{{ .Secrets.<name> }}``. As with every Ansible lookup,
``run`` returns a list: a single term renders to that value as a string, and
several terms render to a comma-joined string unless ``wantlist=true`` is
passed, in which case the list is returned unchanged.

When a secret is missing and a ``create`` function is given, the function is
called as ``create(name)`` and its result is persisted (POSTed to the API, or
written to the YAML file) so later runs find it. ``create`` is a dotted Python
path, ``package.module:function`` or ``package.module.function``; the module is
imported when a secret is actually missing — never eagerly — so passing
``create`` is safe even in environments where the module is not importable (the
strangsible worker runs without the project directory on ``sys.path``). Two
directories are searched for the create module automatically: a ``secretgen``
directory next to the plugin itself (``dirname(__file__)/../secretgen``), and a
``secretgen`` directory next to the playbook (``<playbook_dir>/plugins/secretgen``
— the layout projects use; under the worker the loaded plugin is the embedded
copy, whose own directory holds no project files). Each existing directory is
temporarily added to ``sys.path`` for the import, so modules placed there
resolve without ``PYTHONPATH`` setup. The module is imported and the attribute
called with the secret name. It may return a string or a list of strings.
"""

from __future__ import annotations

import importlib
import json
import os
import ssl
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

from ansible.errors import AnsibleError
from ansible.plugins.lookup import LookupBase

try:
    import yaml
except ImportError:  # pragma: no cover - PyYAML ships with Ansible
    yaml = None

DOCUMENTATION = """
    name: strangsible_secret
    short_description: read a secret from the strangsible secret store
    description:
        - Returns the current (last) value of a project secret.
        - Reads from a remote or local strangsible REST API, or from a local YAML file.
        - Can create and store a missing secret with a custom create function.
    author: strangsible
    options:
      create:
        description:
            - Dotted Python path (I(module:function) or I(module.function)) called as
              C(create(name)) when the secret is not set; the result is stored.
            - The module is imported only when a secret is actually missing, so
              passing C(create) is safe even where the module is not importable
              (e.g. under the strangsible worker, which runs without the project
              directory on C(sys.path)).
            - A C(secretgen) directory next to this plugin
              (C(dirname(__file__)/../secretgen)) or next to the playbook
              (C(<playbook_dir>/plugins/secretgen)) is found automatically —
              those directories are temporarily added to C(sys.path) for the
              import.
        type: str
        env:
          - name: STRANGSIBLE_CREATE
        version_added: ""
      project:
        description:
            - Project the secret belongs to. Defaults to the C(strangsible_project)
              extra var injected by the strangsible worker, then the
              C(STRANGSIBLE_PROJECT) environment variable.
        type: str
        version_added: ""
      file:
        description:
            - YAML file used when STRANGSIBLE_LOCAL is set. Defaults to
              C(STRANGSIBLE_LOCAL_FILE) or C(strangsible-secrets.yml).
        type: str
        version_added: ""
"""

_ENV_URL = "STRANGSIBLE_URL"
_ENV_TOKEN = "STRANGSIBLE_TOKEN"
_ENV_LOCAL = "STRANGSIBLE_LOCAL"
_ENV_LOCAL_FILE = "STRANGSIBLE_LOCAL_FILE"
_ENV_LOCAL_URL = "STRANGSIBLE_LOCAL_URL"
_ENV_PROJECT = "STRANGSIBLE_PROJECT"

_DEFAULT_LOCAL_FILE = "strangsible-secrets.yml"
_DEFAULT_LOCAL_URL = "http://127.0.0.1:8080"
_HTTP_TIMEOUT = 30
_TRUTHY = {"1", "true", "yes", "on"}


def _is_truthy(value: str | None) -> bool:
    return (value or "").strip().lower() in _TRUTHY


def _import_callable(spec: str):
    """Resolve a dotted create-function path to a callable.

    Accepts ``package.module:function`` and ``package.module.function``; the
    last component is the attribute when a colon is absent.
    """
    if ":" in spec:
        module_name, _, attr = spec.partition(":")
    elif "." in spec:
        module_name, _, attr = spec.rpartition(".")
    else:
        raise AnsibleError(f"strangsible_secret: invalid create function {spec!r}")
    if not module_name or not attr:
        raise AnsibleError(f"strangsible_secret: invalid create function {spec!r}")
    try:
        module = importlib.import_module(module_name)
    except ImportError as exc:
        raise AnsibleError(f"strangsible_secret: cannot import {module_name!r}: {exc}") from exc
    func = getattr(module, attr, None)
    if func is None or not callable(func):
        raise AnsibleError(f"strangsible_secret: {spec!r} is not a callable")
    return func


def _create_search_dirs(playbook_dir: Any) -> list[str]:
    """Directories searched for create modules, in priority order.

    The first is the ``secretgen`` directory next to the plugin itself, the
    documented automatic location. The second is the project's own
    ``plugins/secretgen`` next to the playbook: under the strangsible worker
    the loaded plugin is the embedded copy, whose ``__file__`` lives in the
    worker's runtime directory, so a project's create module is only reachable
    relative to the playbook.
    """
    dirs = [
        os.path.join(
            os.path.dirname(os.path.realpath(__file__)), os.pardir, "secretgen"
        )
    ]
    if playbook_dir:
        project_dir = os.path.join(str(playbook_dir), "plugins", "secretgen")
        if project_dir not in dirs:
            dirs.append(project_dir)
    return dirs


def _resolve_create(create_spec: str, search_dirs: list[str] | None = None):
    """Import the create function; only call it when a secret is missing.

    Importing eagerly would fail runs whose secrets are all stored, because
    the create module may not be importable in every environment (the
    strangsible worker runs without the project directory on ``sys.path``).
    Each existing directory in ``search_dirs`` (see ``_create_search_dirs``)
    is temporarily added to ``sys.path`` for the import, so modules placed
    there resolve without any ``PYTHONPATH`` setup.
    """
    dirs = _create_search_dirs(None) if search_dirs is None else search_dirs
    added = []
    for d in reversed(dirs):
        if os.path.isdir(d) and d not in sys.path:
            sys.path.insert(0, d)
            added.append(d)
    try:
        return _import_callable(create_spec)
    except AnsibleError as exc:
        raise AnsibleError(
            f"{exc}; the create module must be importable — a secretgen "
            "directory next to the plugin or next to the playbook "
            "(plugins/secretgen) is found automatically, otherwise put the "
            "module on PYTHONPATH"
        ) from exc
    finally:
        for d in added:
            sys.path.remove(d)


def _normalize_values(raw: Any, name: str) -> list[str]:
    """Coerce a create-function result to a non-empty list of strings."""
    if isinstance(raw, str):
        values = [raw]
    elif isinstance(raw, (list, tuple)):
        values = [str(v) for v in raw]
    else:
        raise AnsibleError(
            f"strangsible_secret: create for {name!r} returned {type(raw).__name__}, "
            "expected a string or a list of strings"
        )
    values = [v for v in values if v != ""]
    if not values:
        raise AnsibleError(f"strangsible_secret: create for {name!r} returned no value")
    return values


class LookupModule(LookupBase):
    def run(self, terms, variables=None, **kwargs):
        variables = variables or {}
        project = (
            kwargs.get("project")
            or variables.get("strangsible_project")
            or os.environ.get(_ENV_PROJECT)
        )
        create_spec = kwargs.get("create") or os.environ.get("STRANGSIBLE_CREATE")
        create_dirs = (
            _create_search_dirs(variables.get("playbook_dir")) if create_spec else None
        )

        base_url = os.environ.get(_ENV_URL, "").strip()
        if base_url:
            mode = "http"
        elif _is_truthy(os.environ.get(_ENV_LOCAL)):
            mode = "file"
        else:
            # Default: the local server the worker points at, derived from
            # server.yml's listen address; fall back to loopback:8080.
            mode = "http"
            base_url = os.environ.get(_ENV_LOCAL_URL, "").strip() or _DEFAULT_LOCAL_URL

        if not project:
            raise AnsibleError(
                "strangsible_secret: no project given; pass project=, run with the "
                "strangsible_project extra var, or set STRANGSIBLE_PROJECT"
            )

        if mode == "file":
            path = kwargs.get("file") or os.environ.get(_ENV_LOCAL_FILE) or _DEFAULT_LOCAL_FILE
            return self._run_file(terms, project, path, create_spec, create_dirs)
        return self._run_http(terms, project, base_url, create_spec, create_dirs)

    # -- REST API backend ----------------------------------------------------

    def _run_http(self, terms, project, base_url, create_spec, create_dirs):
        return [self._http_one(name, project, base_url, create_spec, create_dirs) for name in terms]

    def _http_one(self, name, project, base_url, create_spec, create_dirs):
        root = base_url.rstrip("/")
        url = f"{root}/api/v1/projects/{urllib.parse.quote(project)}/secrets/{urllib.parse.quote(name)}"
        try:
            body = self._http_request(url)
        except _NotFound:
            create_func = _resolve_create(create_spec, create_dirs) if create_spec else None
            if create_func is None:
                raise AnsibleError(f"strangsible_secret: secret {name!r} not found in project {project!r}")
            values = _normalize_values(create_func(name), name)
            created = self._http_post(root, project, name, values)
            if not created:
                # A concurrent run stored its own value; the store wins.
                try:
                    body = self._http_request(url)
                except _NotFound:  # pragma: no cover - it existed a moment ago
                    body = None
                stored = (body or {}).get("values") or []
                if stored:
                    return str(stored[-1])
            return values[-1]
        values = body.get("values") or []
        if not values:
            raise AnsibleError(f"strangsible_secret: secret {name!r} in project {project!r} has no values")
        return str(values[-1])

    def _http_request(self, url, method="GET", payload=None, accept_conflict=False):
        data = None
        headers = {"Accept": "application/json"}
        token = os.environ.get(_ENV_TOKEN)
        if token:
            headers["Authorization"] = f"Bearer {token}"
        if payload is not None:
            data = json.dumps(payload).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        ctx = self._ssl_context()
        try:
            with urllib.request.urlopen(req, timeout=_HTTP_TIMEOUT, context=ctx) as resp:
                return json.loads(resp.read().decode("utf-8"))
        except urllib.error.HTTPError as exc:
            if exc.code == 404:
                raise _NotFound(name=url) from exc
            if exc.code == 409 and accept_conflict:
                # A concurrent run created the secret first; its value wins.
                return None
            detail = exc.read().decode("utf-8", "replace")
            raise AnsibleError(
                f"strangsible_secret: {method} {url} failed with HTTP {exc.code}: {detail}"
            ) from exc
        except urllib.error.URLError as exc:
            raise AnsibleError(f"strangsible_secret: cannot reach {url}: {exc.reason}") from exc

    def _http_post(self, root, project, name, values):
        """POST a new secret; returns False when it already existed (409)."""
        url = f"{root}/api/v1/projects/{urllib.parse.quote(project)}/secrets"
        result = self._http_request(url, method="POST", payload={"name": name, "values": values}, accept_conflict=True)
        return result is not None

    @staticmethod
    def _ssl_context():
        # STRANGSIBLE_INSECURE skips certificate verification for servers with a
        # self-signed certificate; it is opt-in and never the default.
        if _is_truthy(os.environ.get("STRANGSIBLE_INSECURE")):
            ctx = ssl.create_default_context()
            ctx.check_hostname = False
            ctx.verify_mode = ssl.CERT_NONE
            return ctx
        return ssl.create_default_context()

    # -- YAML file backend ---------------------------------------------------

    def _run_file(self, terms, project, path, create_spec, create_dirs):
        if yaml is None:
            raise AnsibleError("strangsible_secret: PyYAML is required for STRANGSIBLE_LOCAL file mode")
        data = self._read_yaml(path)
        results = []
        changed = False
        create_func = None
        for name in terms:
            if name in data:
                results.append(self._file_value(data[name], name))
                continue
            if create_func is None:
                create_func = _resolve_create(create_spec, create_dirs) if create_spec else None
            if create_func is None:
                raise AnsibleError(
                    f"strangsible_secret: secret {name!r} not found in {path!r}"
                )
            values = _normalize_values(create_func(name), name)
            data[name] = values[-1]
            changed = True
            results.append(values[-1])
        if changed:
            self._write_yaml(path, data)
        return results

    @staticmethod
    def _read_yaml(path):
        if not os.path.exists(path):
            return {}
        with open(path, "r", encoding="utf-8") as handle:
            loaded = yaml.safe_load(handle)
        if loaded is None:
            return {}
        if not isinstance(loaded, dict):
            raise AnsibleError(f"strangsible_secret: {path!r} must contain a mapping of secret names")
        return loaded

    @staticmethod
    def _write_yaml(path, data):
        # Create with 0600 so a freshly written secret file is not world-readable.
        text = yaml.safe_dump(data, default_flow_style=False, sort_keys=True)
        flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC
        fd = os.open(path, flags, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)

    @staticmethod
    def _file_value(raw, name):
        # A file entry may be a plain string (current value) or a list of
        # values; the last one is current, matching the API.
        if isinstance(raw, (list, tuple)):
            if not raw:
                raise AnsibleError(f"strangsible_secret: secret {name!r} in file has no values")
            return str(raw[-1])
        return str(raw)


class _NotFound(Exception):
    """Internal signal: the GET returned 404."""

    def __init__(self, name: str) -> None:
        super().__init__(name)
        self.name = name
