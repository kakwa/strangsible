// This file implements the in-process executor: it drives Ansible through an
// embedded CPython interpreter, so no ansible-playbook process is spawned.
package ansible

import (
	"bufio"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	cpy "go.nhat.io/cpy/v3"
	"golang.org/x/sys/unix"

	"github.com/kakwa/strangsible/controller/ssh"
	"github.com/kakwa/strangsible/controller/worker/protocol"
)

// setupScript captures Python output, clears state that blocks a second CLI
// run, and guards signal.signal so Ansible cannot clobber Go's SIGINT/SIGTERM handlers.
const setupScript = `
import io as _strangsible_io
import os as _strangsible_os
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

def _strangsible_push_env(overrides):
    saved = {}
    for k, v in overrides.items():
        saved[k] = _strangsible_os.environ.get(k)
        _strangsible_os.environ[k] = v
    return saved

def _strangsible_pop_env(saved):
    for k, v in saved.items():
        if v is None:
            _strangsible_os.environ.pop(k, None)
        else:
            _strangsible_os.environ[k] = v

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
    # process, so the options vars of a later Run would be ignored.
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
	args    []string
	dir     string
	env     map[string]string
	onEvent func(StreamEvent)
	reply   chan response
}

type response struct {
	result Result
	err    error
}

type runnerEvent struct {
	Type       string `json:"type"`
	Seq        uint64 `json:"seq,omitempty"`
	Task       string `json:"task,omitempty"`
	Host       string `json:"host,omitempty"`
	Status     string `json:"status,omitempty"`
	Diff       string `json:"diff,omitempty"`
	Error      string `json:"error,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

//go:embed plugins/connection/*.py plugins/callback/*.py plugins/action/*.py plugins/lookup/*.py
var pluginFS embed.FS

// installPlugins materializes the embedded Ansible plugins (connection/,
// callback/, action/, lookup/) into dir so the plugin loader can find them.
func installPlugins(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(dir)
		return "", err
	}
	for _, kind := range []string{"connection", "callback", "action", "lookup"} {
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

// Runner owns a dedicated OS thread with an embedded CPython interpreter; all
// Python calls happen there, so the GIL is never handed between goroutines.
type Runner struct {
	requests  chan request
	closed    chan struct{}
	closeOnce sync.Once
	setup     string
	bridge    *ssh.Bridge
	pluginDir string

	// Event pipe carries live task events from the Python callback to Go
	// without cgo callbacks. readEvents drains eventR until eventW closes.
	eventR     *os.File
	eventW     *os.File
	readerDone chan struct{}
	eventMu    sync.Mutex
	activeSeq  uint64
	activeCb   func(StreamEvent)
	activeDone chan struct{}
}

// prependEnvPath prepends dir to the path-list environment variable key.
func prependEnvPath(key, dir string) error {
	if existing := os.Getenv(key); existing != "" {
		dir += string(os.PathListSeparator) + existing
	}
	return os.Setenv(key, dir)
}

// NewRunner starts the embedded interpreter's worker thread; workdir must exist
// and be writable. Paths given to Python are absolute: runs chdir per playbook.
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

	if err := prependEnvPath("ANSIBLE_CALLBACK_PLUGINS", filepath.Join(dir, "callback")); err != nil {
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

	// Captured output is stored verbatim, so force plain text: NOCOLOR,
	// FORCE_COLOR=0 and NOCOWS override ansible.cfg, set before import.
	for _, setting := range [][2]string{
		{"ANSIBLE_NOCOLOR", "1"},
		{"ANSIBLE_FORCE_COLOR", "0"},
		{"ANSIBLE_NOCOWS", "1"},
	} {
		if err := os.Setenv(setting[0], setting[1]); err != nil {
			return fail(err)
		}
	}

	// The strangsible_secret lookup reads the secret store; lookups need no
	// enabled list, only a search path, set before import. Our directory goes
	// first so the embedded plugin shadows a same-named project plugin.
	if err := prependEnvPath("ANSIBLE_LOOKUP_PLUGINS", filepath.Join(dir, "lookup")); err != nil {
		return fail(err)
	}

	var eventFDs [2]int
	if err := unix.Pipe2(eventFDs[:], unix.O_CLOEXEC); err != nil {
		return fail(fmt.Errorf("create event pipe: %w", err))
	}
	r.eventR = os.NewFile(uintptr(eventFDs[0]), "strangsible-event-r")
	r.eventW = os.NewFile(uintptr(eventFDs[1]), "strangsible-event-w")
	r.readerDone = make(chan struct{})
	eventSetup := fmt.Sprintf("import builtins\nbuiltins._strangsible_event_fd = %d\n", r.eventW.Fd())
	r.setup = eventSetup + r.setup

	if multi != nil {
		if err := os.Setenv("ANSIBLE_CONNECTION_PLUGINS", filepath.Join(dir, "connection")); err != nil {
			_ = r.eventW.Close()
			_ = r.eventR.Close()
			return fail(err)
		}
		// The embedded synchronize action plugin routes the transfer through
		// the bridge, so it must be loaded ahead of the project's.
		if err := os.Setenv("ANSIBLE_ACTION_PLUGINS", filepath.Join(dir, "action")); err != nil {
			_ = r.eventW.Close()
			_ = r.eventR.Close()
			return fail(err)
		}
		bridge, err := ssh.NewBridge(multi, workdir)
		if err != nil {
			_ = r.eventW.Close()
			_ = r.eventR.Close()
			return fail(err)
		}
		r.bridge = bridge
		r.setup = bridge.PythonSetup() + r.setup
	}

	go r.readEvents()

	ready := make(chan error, 1)
	go r.serve(ready)
	if err := <-ready; err != nil {
		r.Close()
		return nil, err
	}

	return r, nil
}

func (r *Runner) readEvents() {
	defer close(r.readerDone)
	reader := bufio.NewReader(r.eventR)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var ev runnerEvent
			if jerr := json.Unmarshal(line, &ev); jerr == nil {
				switch ev.Type {
				case protocol.EventTaskStart:
					r.eventMu.Lock()
					cb := r.activeCb
					r.eventMu.Unlock()
					if cb != nil {
						cb(StreamEvent{
							Type: protocol.EventTaskStart,
							TaskStart: &TaskStart{
								Task:      ev.Task,
								StartedAt: parseTimestamp(ev.StartedAt),
							},
						})
					}
				case protocol.EventTask:
					r.eventMu.Lock()
					cb := r.activeCb
					r.eventMu.Unlock()
					if cb != nil {
						cb(StreamEvent{
							Type: protocol.EventTask,
							Task: &TaskResult{
								Task:       ev.Task,
								Host:       ev.Host,
								Status:     ev.Status,
								Diff:       ev.Diff,
								Error:      ev.Error,
								FinishedAt: parseTimestamp(ev.FinishedAt),
							},
						})
					}
				case "end":
					r.eventMu.Lock()
					if ev.Seq == r.activeSeq && r.activeDone != nil {
						close(r.activeDone)
						r.activeDone = nil
						r.activeCb = nil
					}
					r.eventMu.Unlock()
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				// Any remaining waiter unblocks via readerDone.
				return
			}
			return
		}
	}
}

func (r *Runner) beginRunEvents(onEvent func(StreamEvent)) (uint64, chan struct{}) {
	r.eventMu.Lock()
	defer r.eventMu.Unlock()
	r.activeSeq++
	r.activeCb = onEvent
	done := make(chan struct{})
	r.activeDone = done
	return r.activeSeq, done
}

func (r *Runner) finishRunEvents(seq uint64, done <-chan struct{}) {
	if r.eventW == nil {
		return
	}
	marker := fmt.Sprintf("{\"type\":\"end\",\"seq\":%d}\n", seq)
	if _, err := io.WriteString(r.eventW, marker); err != nil {
		r.eventMu.Lock()
		r.activeCb = nil
		r.activeDone = nil
		r.eventMu.Unlock()
		return
	}
	select {
	case <-done:
	case <-r.readerDone:
	}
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
		result, err := r.run(req.dir, req.env, req.onEvent, req.args)
		req.reply <- response{result: result, err: err}
	}
}

// Run invokes ansible-playbook with args in the embedded interpreter and
// returns its exit code and the structured results recorded by the callbacks.
func (r *Runner) Run(args ...string) (Result, error) {
	return r.RunDirStream("", nil, args...)
}

// RunStream is like Run, invoking onEvent as tasks start and complete during the run.
func (r *Runner) RunStream(onEvent func(StreamEvent), args ...string) (Result, error) {
	return r.RunDirStream("", onEvent, args...)
}

// RunDir is like Run but chdirs the interpreter for the call; Ansible resolves
// ansible.cfg, relative playbooks and roles against the working directory.
func (r *Runner) RunDir(dir string, args ...string) (Result, error) {
	return r.RunDirStream(dir, nil, args...)
}

// RunDirStream is like RunDir, invoking onEvent as tasks start and complete during the run.
func (r *Runner) RunDirStream(dir string, onEvent func(StreamEvent), args ...string) (Result, error) {
	return r.RunDirEnvStream(dir, nil, onEvent, args...)
}

// RunDirEnvStream is like RunDirStream, setting env in the interpreter's
// environment for the duration of the run and restoring it afterwards.
func (r *Runner) RunDirEnvStream(dir string, env map[string]string, onEvent func(StreamEvent), args ...string) (Result, error) {
	if len(args) == 0 {
		return Result{}, errors.New("ansible: no arguments given")
	}

	reply := make(chan response, 1)
	req := request{args: append([]string(nil), args...), dir: dir, env: maps.Clone(env), onEvent: onEvent, reply: reply}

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
		if r.eventW != nil {
			_ = r.eventW.Close()
		}
		if r.readerDone != nil {
			<-r.readerDone
		}
		if r.eventR != nil {
			_ = r.eventR.Close()
		}
		if r.bridge != nil {
			r.bridge.Close()
		}
		if r.pluginDir != "" {
			_ = os.RemoveAll(r.pluginDir)
		}
	})
}

func (r *Runner) run(dir string, env map[string]string, onEvent func(StreamEvent), args []string) (result Result, err error) {
	if rc := cpy.PyRun_SimpleString("_strangsible_reset_ansible()"); rc != 0 {
		return Result{}, pythonError("ansible: failed to reset state")
	}

	if len(env) > 0 {
		var b strings.Builder
		b.WriteString("_strangsible_saved_env = _strangsible_push_env({")
		for k, v := range env {
			b.WriteString(pyString(k))
			b.WriteString(":")
			b.WriteString(pyString(v))
			b.WriteString(",")
		}
		b.WriteString("})")
		if rc := cpy.PyRun_SimpleString(b.String()); rc != 0 {
			return Result{}, pythonError("ansible: failed to set environment variables")
		}
		defer func() {
			_ = cpy.PyRun_SimpleString("_strangsible_pop_env(_strangsible_saved_env)")
		}()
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

	// The ansible CLI treats sys.argv[0] as the program name, so the list
	// must start with one; otherwise the first real argument is dropped.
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

	seq, eventsDone := r.beginRunEvents(onEvent)
	ret := main.CallObject(nil)
	r.finishRunEvents(seq, eventsDone)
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

	// Read structured data while the interpreter is still on this thread,
	// keeping the callback objects alive for conversion.
	result.Hosts, result.Tasks, result.Errors = readResults()
	result.Facts = readFacts()
	result.DisplayTail = displayTail(buf)

	return result, err
}

// displayTail returns the last 4 KiB of the run's display output, used only to
// explain failed runs; the full transcript is never retained.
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
