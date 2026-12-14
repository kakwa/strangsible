// This file implements the in-process executor: it drives Ansible through an
// embedded CPython interpreter that calls the Ansible Python API, so no
// ansible-playbook process is spawned.
package ansible_playbook_wrapper

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	cpy "go.nhat.io/cpy/v3"

	"github.com/kakwa/strangsible/controller/ssh"
)

// setupScript defines the helpers used for capturing Python output and for
// clearing the global state that prevents Ansible's CLI from being run twice
// in the same interpreter.
//
// It also installs a guard around signal.signal. Ansible's TaskQueueManager
// replaces the process-wide SIGINT/SIGTERM handlers with its own during a
// run, clobbering the C-level handlers the host runtime (Go's os/signal)
// installed for signal delivery, and the Python API cannot restore arbitrary
// C handlers afterwards. Refusing to install handlers for those signals keeps
// SIGINT/SIGTERM delivery working for the life of the process.
const setupScript = `
import io as _strangsible_io
import signal as _strangsible_signal
# The callbacks write their objects into these modules; they are cleared at
# the start of every run so a playbook cannot inherit data from an earlier one.
import sys as _strangsible_stores_sys
import types as _strangsible_stores_types

_strangsible_facts_store = _strangsible_stores_sys.modules.get('strangsible_facts_store')
if _strangsible_facts_store is None:
    _strangsible_facts_store = _strangsible_stores_types.ModuleType('strangsible_facts_store')
    _strangsible_stores_sys.modules['strangsible_facts_store'] = _strangsible_facts_store
_strangsible_facts_store.facts = {}

_strangsible_results_store = _strangsible_stores_sys.modules.get('strangsible_results_store')
if _strangsible_results_store is None:
    _strangsible_results_store = _strangsible_stores_types.ModuleType('strangsible_results_store')
    _strangsible_stores_sys.modules['strangsible_results_store'] = _strangsible_results_store
_strangsible_results_store.results = []
_strangsible_results_store.summary = []
_strangsible_results_store.errors = []

_strangsible_orig_signal = _strangsible_signal.signal
_strangsible_protected = (_strangsible_signal.SIGINT, _strangsible_signal.SIGTERM)

def _strangsible_guarded_signal(signum, handler):
    if signum in _strangsible_protected:
        return _strangsible_signal.getsignal(signum)
    return _strangsible_orig_signal(signum, handler)

_strangsible_signal.signal = _strangsible_guarded_signal

class _StrangsibleBuffer(_strangsible_io.RawIOBase):
    def __init__(self):
        super().__init__()
        self._buf = _strangsible_io.BytesIO()

    def writable(self):
        return True

    def write(self, data):
        return self._buf.write(data)

    def getvalue(self):
        return self._buf.getvalue().decode('utf-8', 'replace')

def _strangsible_new_stdout():
    return _strangsible_io.TextIOWrapper(_StrangsibleBuffer(), encoding='utf-8', errors='replace', line_buffering=True)

def _strangsible_reset_ansible():
    import warnings
    warnings.filterwarnings('ignore', message='AnsibleProjectFinder has already been configured')

    # Drop facts and results gathered by the previous run.
    _strangsible_facts_store.facts = {}
    _strangsible_results_store.results = []
    _strangsible_results_store.summary = []
    _strangsible_results_store.errors = []

    # Ansible caches parsed CLI args and vault secrets in process-wide
    # singletons. Clear them so each Run gets a fresh set of arguments.
    from ansible.parsing.vault import VaultSecretsContext
    from ansible.utils.context_objects import GlobalCLIArgs
    from ansible.utils import vars as _strangsible_vars
    VaultSecretsContext._current = None
    GlobalCLIArgs._Singleton__instance = None

    # load_extra_vars and load_options_vars memoize their parsed result in a
    # function attribute on first use. Without clearing them, the first Run's
    # --extra-vars (or the absence of any) is served to every later Run in the
    # process, so a secret file injected for a later Run would be ignored.
    _strangsible_vars.load_extra_vars.extra_vars = None
    _strangsible_vars.load_options_vars.options_vars = None

    # Ansible modules each create their own Display() instance at import
    # time, and every instance deduplicates messages for the life of the
    # process. Clear the memory of all live instances so messages repeated
    # from a new run are shown again.
    import sys as _strangsible_sys
    from ansible.utils.display import Display as _strangsible_Display
    for _mod in list(_strangsible_sys.modules.values()):
        for _attr in ('display', '_display'):
            _d = getattr(_mod, _attr, None)
            if isinstance(_d, _strangsible_Display):
                _d._errors.clear()
                _d._warns.clear()
                _d._deprecations.clear()
`

type request struct {
	args  []string
	dir   string
	reply chan response
}

type response struct {
	result Result
	err    error
}

//go:embed plugins/connection/*.py plugins/callback/*.py plugins/action/*.py
var pluginFS embed.FS

// installPlugins materializes the embedded Ansible plugins into dir so the
// plugin loader can find them, and returns dir. It contains the connection/,
// callback/ and action/ subdirectories.
func installPlugins(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(dir)
		return "", err
	}
	for _, kind := range []string{"connection", "callback", "action"} {
		if err := os.MkdirAll(filepath.Join(dir, kind), 0o700); err != nil {
			return fail(err)
		}
		entries, err := pluginFS.ReadDir(filepath.Join("plugins", kind))
		if err != nil {
			return fail(err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			path := filepath.Join("plugins", kind, entry.Name())
			data, err := pluginFS.ReadFile(path)
			if err != nil {
				return fail(err)
			}
			if err := os.WriteFile(filepath.Join(dir, kind, entry.Name()), data, 0o600); err != nil {
				return fail(err)
			}
		}
	}
	return dir, nil
}

// Runner owns a dedicated OS thread with an embedded CPython interpreter.
// All Python API calls happen on that thread, so the GIL never has to be
// handed between Go goroutines.
type Runner struct {
	requests  chan request
	closed    chan struct{}
	closeOnce sync.Once
	setup     string
	bridge    *ssh.Bridge
	pluginDir string
}

// NewRunner initializes the embedded interpreter and starts its worker thread.
// workdir holds this process's runtime files (the embedded Ansible plugins
// and, when multi is non-nil, the SSH bridge lock file); it must exist and be
// writable by the process and by every worker it forks. A non-nil dispatcher
// enables the Go-managed SSH connection plugin.
//
// The paths handed to the embedded Python (plugin directories, bridge lock)
// are always absolute: each run chdirs into the playbook's directory, so a
// relative path would resolve against it in the forked workers.
func NewRunner(multi *ssh.Multi, workdir string) (*Runner, error) {
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir: %w", err)
	}
	workdir = abs

	r := &Runner{
		requests: make(chan request),
		closed:   make(chan struct{}),
		setup:    setupScript,
	}

	dir, err := installPlugins(filepath.Join(workdir, fmt.Sprintf("plugins-%d", os.Getpid())))
	if err != nil {
		return nil, fmt.Errorf("install Ansible plugins: %w", err)
	}
	r.pluginDir = dir
	fail := func(err error) (*Runner, error) {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	callbackPath := filepath.Join(dir, "callback")
	if existing := os.Getenv("ANSIBLE_CALLBACK_PLUGINS"); existing != "" {
		callbackPath += string(os.PathListSeparator) + existing
	}
	if err := os.Setenv("ANSIBLE_CALLBACK_PLUGINS", callbackPath); err != nil {
		return fail(err)
	}
	enabled := os.Getenv("ANSIBLE_CALLBACKS_ENABLED")
	for _, name := range []string{"strangsible_facts", "strangsible_results"} {
		if strings.Contains(enabled, name) {
			continue
		}
		if enabled != "" {
			enabled += ","
		}
		enabled += name
		if err := os.Setenv("ANSIBLE_CALLBACKS_ENABLED", enabled); err != nil {
			return fail(err)
		}
	}

	// Captured output (task diffs, log tails) is stored and displayed
	// verbatim, so force plain text regardless of ansible.cfg or the
	// inherited environment: NOCOLOR disables ANSI coloring and
	// FORCE_COLOR=0 overrides a config that would re-enable it, and
	// NOCOWS skips the cow banner even when ansible.cfg enables it.
	// Environment variables take precedence over ansible.cfg, and these
	// are set before the embedded interpreter imports ansible.
	for _, setting := range [][2]string{
		{"ANSIBLE_NOCOLOR", "1"},
		{"ANSIBLE_FORCE_COLOR", "0"},
		{"ANSIBLE_NOCOWS", "1"},
	} {
		if err := os.Setenv(setting[0], setting[1]); err != nil {
			return fail(err)
		}
	}

	if multi != nil {
		if err := os.Setenv("ANSIBLE_CONNECTION_PLUGINS", filepath.Join(dir, "connection")); err != nil {
			return fail(err)
		}
		// The embedded synchronize action plugin routes the transfer through
		// the bridge, so it must be loaded ahead of the project's.
		if err := os.Setenv("ANSIBLE_ACTION_PLUGINS", filepath.Join(dir, "action")); err != nil {
			return fail(err)
		}
		bridge, err := ssh.NewBridge(multi, workdir)
		if err != nil {
			return fail(err)
		}
		r.bridge = bridge
		r.setup = bridge.PythonSetup() + setupScript
	}

	ready := make(chan error, 1)
	go r.serve(ready)
	if err := <-ready; err != nil {
		r.Close()
		return nil, err
	}

	return r, nil
}

func (r *Runner) serve(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(r.closed)

	cpy.Py_InitializeEx(false) // leave Go's signal handlers in place
	defer cpy.Py_Finalize()

	if rc := cpy.PyRun_SimpleString(r.setup); rc != 0 {
		ready <- pythonError("ansible: failed to initialize Python")
		return
	}
	ready <- nil

	for req := range r.requests {
		result, err := run(req.dir, req.args)
		req.reply <- response{result: result, err: err}
	}
}

// Run invokes ansible-playbook with args in the embedded interpreter and
// returns its exit code and the structured results recorded by the callbacks.
func (r *Runner) Run(args ...string) (Result, error) {
	return r.RunDir("", args...)
}

// RunDir is like Run but changes the working directory of the embedded
// interpreter for the duration of the call. Ansible resolves ansible.cfg,
// relative playbook paths and roles relative to the working directory, so
// runs of a project's playbooks should use that project's directory.
func (r *Runner) RunDir(dir string, args ...string) (Result, error) {
	if len(args) == 0 {
		return Result{}, errors.New("ansible: no arguments given")
	}

	reply := make(chan response, 1)
	req := request{args: append([]string(nil), args...), dir: dir, reply: reply}

	select {
	case r.requests <- req:
	case <-r.closed:
		return Result{}, errors.New("ansible: runner is closed")
	}

	resp := <-reply
	return resp.result, resp.err
}

// Close shuts down the embedded interpreter. It is safe to call more than once.
func (r *Runner) Close() {
	r.closeOnce.Do(func() {
		close(r.requests)
		<-r.closed
		if r.bridge != nil {
			r.bridge.Close()
		}
		if r.pluginDir != "" {
			_ = os.RemoveAll(r.pluginDir)
		}
	})
}

func run(dir string, args []string) (result Result, err error) {
	if rc := cpy.PyRun_SimpleString("_strangsible_reset_ansible()"); rc != 0 {
		return Result{}, pythonError("ansible: failed to reset state")
	}

	if dir != "" {
		snippet := "import os as _strangsible_os\n" +
			"_strangsible_cwd = _strangsible_os.getcwd()\n" +
			"_strangsible_os.chdir(" + pyString(dir) + ")"
		if rc := cpy.PyRun_SimpleString(snippet); rc != 0 {
			return Result{}, pythonError("ansible: failed to change working directory")
		}
		defer func() {
			_ = cpy.PyRun_SimpleString("_strangsible_os.chdir(_strangsible_cwd)")
		}()
	}

	// The ansible CLI parses sys.argv[1:] and treats sys.argv[0] as the
	// program name, so the list must start with one; otherwise the first
	// real argument (e.g. --diff) is silently dropped.
	argv := cpy.PyList_New(len(args) + 1)
	defer argv.DecRef()
	for i, arg := range append([]string{"ansible-playbook"}, args...) {
		if cpy.PyList_SetItem(argv, i, cpy.PyUnicode_FromString(arg)) != 0 {
			return Result{}, pythonError("ansible: failed to build argv")
		}
	}
	cpy.PySys_SetObject("argv", argv)

	mainMod := cpy.PyImport_AddModule("__main__")
	factory := mainMod.GetAttrString("_strangsible_new_stdout")
	if factory == nil {
		return Result{}, pythonError("ansible: missing output helper")
	}
	buf := factory.CallObject(nil)
	factory.DecRef()
	if buf == nil {
		return Result{}, pythonError("ansible: failed to create output buffer")
	}

	oldOut := cpy.PySys_GetObject("stdout")
	oldErr := cpy.PySys_GetObject("stderr")
	cpy.PySys_SetObject("stdout", buf)
	cpy.PySys_SetObject("stderr", buf)
	defer func() {
		cpy.PySys_SetObject("stdout", oldOut)
		cpy.PySys_SetObject("stderr", oldErr)
		buf.DecRef()
	}()

	playbook := cpy.PyImport_ImportModule("ansible.cli.playbook")
	if playbook == nil {
		return Result{}, pythonError("ansible: failed to import ansible.cli.playbook")
	}
	defer playbook.DecRef()

	main := playbook.GetAttrString("main")
	if main == nil {
		return Result{}, pythonError("ansible: cli entrypoint not found")
	}
	defer main.DecRef()

	ret := main.CallObject(nil)
	if ret == nil {
		if !cpy.PyErr_ExceptionMatches(cpy.PyExc_SystemExit) {
			return Result{DisplayTail: displayTail(buf)}, pythonError("ansible: playbook run failed")
		}

		exc := cpy.PyErr_GetRaisedException()
		if exc != nil {
			code := exc.GetAttrString("code")
			switch {
			case cpy.PyLong_Check(code):
				result.ExitCode = cpy.PyLong_AsLong(code)
			case code == nil || code == cpy.Py_None:
				result.ExitCode = 0
			default:
				result.ExitCode = 1
				err = fmt.Errorf("ansible: SystemExit(%s)", cpy.PyUnicode_AsUTF8(code.Str()))
			}
			decRef(code)
			exc.DecRef()
		}
		cpy.PyErr_Clear()
	} else {
		if cpy.PyLong_Check(ret) {
			result.ExitCode = cpy.PyLong_AsLong(ret)
		}
		ret.DecRef()
	}

	// All structured data comes from the callback modules: reading it while
	// the interpreter is still on this thread keeps the objects alive for
	// the conversion and avoids any dependency on the display output.
	result.Hosts, result.Tasks, result.Errors = readResults()
	result.Facts = readFacts()
	result.DisplayTail = displayTail(buf)

	return result, err
}

// displayTail returns the last 4 KiB of the run's display output, as captured
// by the buffer installed over sys.stdout/sys.stderr. It is used only to
// explain failed runs: the full transcript is never retained.
func displayTail(buf *cpy.PyObject) string {
	if buf == nil {
		return ""
	}
	// buf is the TextIOWrapper installed as sys.stdout; its underlying
	// _StrangsibleBuffer (the "buffer" attribute) exposes getvalue().
	underlying := buf.GetAttrString("buffer")
	if underlying == nil {
		cpy.PyErr_Clear()
		return ""
	}
	defer underlying.DecRef()
	gv := underlying.GetAttrString("getvalue")
	if gv == nil {
		cpy.PyErr_Clear()
		return ""
	}
	defer gv.DecRef()
	text := gv.CallObject(nil)
	if text == nil {
		cpy.PyErr_Clear()
		return ""
	}
	defer text.DecRef()
	s := cpy.PyUnicode_AsUTF8(text)
	const maxTail = 4096
	if len(s) > maxTail {
		s = s[len(s)-maxTail:]
	}
	return s
}

// pyString renders s as a Python string literal. Go's quoting uses only
// escapes that Python also understands (\", \\, \n, \t, \uXXXX).
func pyString(s string) string {
	return strconv.Quote(s)
}

func pythonError(what string) error {
	exc := cpy.PyErr_GetRaisedException()
	if exc == nil {
		cpy.PyErr_Clear()
		return errors.New(what)
	}
	defer exc.DecRef()

	text := exc.Str()
	defer decRef(text)

	cpy.PyErr_Clear()
	if text == nil {
		return errors.New(what)
	}
	return fmt.Errorf("%s: %s", what, cpy.PyUnicode_AsUTF8(text))
}

func decRef(obj *cpy.PyObject) {
	if obj != nil {
		obj.DecRef()
	}
}
