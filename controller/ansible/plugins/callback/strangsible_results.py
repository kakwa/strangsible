"""Ansible callback that records structured results for strangsible.

The runner owns the embedded interpreter, so task outcomes, the PLAY RECAP
counters and playbook-level errors are stored as Python objects in a module.
Go reads those objects directly.
"""

from __future__ import annotations

import sys
import types
from typing import Any

from ansible.plugins.callback import CallbackBase
from ansible.playbook.task_include import TaskInclude

_STORE = 'strangsible_results_store'
_DISPLAY_PATCHED = '_strangsible_display_patched'


def _results_store() -> types.ModuleType:
    module = sys.modules.get(_STORE)
    if module is None:
        module = types.ModuleType(_STORE)
        module.results = []
        module.summary = []
        module.errors = []
        sys.modules[_STORE] = module
    return module


def _record_message(kind: str, event: str, message: Any) -> None:
    """Append one play-level message to the current run's store."""
    text = _text(message)
    if not text:
        return
    store = _results_store()
    entries = getattr(store, kind, None)
    if entries is None:
        entries = []
        setattr(store, kind, entries)
    entries.append({'event': _text(event), 'message': text})


def _display_text(summary: Any) -> str:
    """Render a Display warning/error summary the way Ansible prints it."""
    try:
        from ansible._internal import _display_utils
        return _text(_display_utils.format_message(summary, False))
    except Exception:
        event = getattr(summary, 'event', None)
        return _text(getattr(event, 'msg', summary))


def _patch_display() -> None:
    """Keep Ansible's play-level errors as structured events.

    Ansible emits these through Display, not through callback methods. The
    ``_error`` half runs in the controller even when a task was executed in a
    forked worker (worker displays are proxied through it), so patching that
    method captures messages that a patch on ``error`` would lose. Patching
    the class once covers every Display instance; the store is looked up on
    each call so messages land in the current run even though the patch
    outlives a run.
    """
    from ansible.utils.display import Display

    store = _results_store()
    if getattr(store, _DISPLAY_PATCHED, False):
        return
    original_error = Display._error

    def error(self, summary, *args: Any, **kwargs: Any) -> None:
        _record_message('errors', 'error', _display_text(summary))
        return original_error(self, summary, *args, **kwargs)

    Display._error = error
    setattr(store, _DISPLAY_PATCHED, True)


def _text(value: Any) -> str:
    if value is None:
        return ''
    if isinstance(value, str):
        return value
    try:
        return str(value)
    except Exception:
        return ''


class CallbackModule(CallbackBase):
    CALLBACK_VERSION = 2.0
    CALLBACK_TYPE = 'aggregate'
    CALLBACK_NAME = 'strangsible_results'
    CALLBACK_NEEDS_ENABLED = True

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        super().__init__(*args, **kwargs)
        _patch_display()

    def v2_playbook_on_no_hosts_remaining(self) -> None:
        _record_message('errors', 'no_hosts_remaining', 'no hosts remaining')

    def _record(self, result: Any, status: str) -> None:
        host = getattr(result._host, 'name', None) or result._host.get_name()
        task = getattr(result._task, 'name', None) or result._task.get_name()
        diff = ''
        error = ''
        if status in ('changed', 'failed'):
            try:
                # Ansible's own helper renders 'prepared' diffs and unified
                # diffs from before/after, with the same headers as stdout.
                diff = self._get_diff(result._result.get('diff')).rstrip('\n')
            except Exception:
                diff = ''
        if status in ('failed', 'unreachable'):
            error = _text(result._result.get('msg', ''))
        _results_store().results.append({
            'task': _text(task),
            'host': _text(host),
            'status': status,
            'diff': diff,
            'error': error,
        })

    def _record_task(self, result: Any, status: str) -> None:
        if isinstance(result.task, TaskInclude):
            return
        # For loop tasks Ansible displays one line per item via the item
        # callbacks; recording the aggregate too would duplicate them.
        if result.task.loop and 'results' in result._result:
            return
        self._record(result, status)

    def v2_runner_on_ok(self, result: Any) -> None:
        self._record_task(result, 'changed' if result._result.get('changed') else 'ok')

    def v2_runner_on_failed(self, result: Any, ignore_errors: bool = False) -> None:
        self._record_task(result, 'failed')

    def v2_runner_on_unreachable(self, result: Any) -> None:
        self._record_task(result, 'unreachable')

    def v2_runner_on_skipped(self, result: Any) -> None:
        self._record_task(result, 'skipped')

    def v2_runner_item_on_ok(self, result: Any) -> None:
        self._record(result, 'changed' if result._result.get('changed') else 'ok')

    def v2_runner_item_on_failed(self, result: Any) -> None:
        self._record(result, 'failed')

    def v2_runner_item_on_skipped(self, result: Any) -> None:
        self._record(result, 'skipped')

    def v2_playbook_on_stats(self, stats: Any) -> None:
        summary = []
        for host in sorted(stats.processed):
            counters = stats.summarize(host)
            summary.append({
                'host': host,
                'ok': counters['ok'],
                'changed': counters['changed'],
                'unreachable': counters['unreachable'],
                'failed': counters['failures'],
                'skipped': counters['skipped'],
                'rescued': counters['rescued'],
                'ignored': counters['ignored'],
            })
        _results_store().summary = summary
