// This file holds the structured results of a playbook run and maps the
// Python objects recorded by the callbacks into Go values. No output text is
// parsed or retained.
package ansible_playbook_wrapper

import (
	"encoding/json"

	cpy "go.nhat.io/cpy/v3"

	"github.com/kakwa/strangsible/model"
)

const (
	factsStoreModule   = "strangsible_facts_store"
	resultsStoreModule = "strangsible_results_store"
	maxPyMappingDepth  = 32
)

// TaskResult is the outcome of one task on one host.
type TaskResult struct {
	Task   string `json:"task"`
	Host   string `json:"host"`
	Status string `json:"status"`
	Diff   string `json:"diff,omitempty"`
	Error  string `json:"error,omitempty"`
}

// HostSummary is a host's recap counters; the counters are the model's shared
// TaskCounters.
type HostSummary struct {
	Host string `json:"host"`
	store.TaskCounters
}

// Result is the outcome of a playbook run. ExitCode comes from the process;
// Hosts, Tasks, Errors and Facts come from Python objects recorded by the
// callbacks. DisplayTail holds the tail of the display output so a failed
// run can be diagnosed without the full transcript.
type Result struct {
	ExitCode    int                        `json:"exit_code"`
	DisplayTail string                     `json:"display_tail,omitempty"`
	Facts       map[string]json.RawMessage `json:"facts,omitempty"`
	Hosts       []HostSummary              `json:"hosts,omitempty"`
	Tasks       []TaskResult               `json:"tasks,omitempty"`
	Errors      []store.PlaybookLog        `json:"errors,omitempty"`
}

// readResults converts the task results, per-host recap and playbook-level
// errors recorded by the strangsible_results callback into Go structs. Missing
// or malformed fields are skipped: a callback problem must not fail an
// otherwise successful run.
func readResults() (hosts []HostSummary, tasks []TaskResult, errs []store.PlaybookLog) {
	module := importStore(resultsStoreModule)
	if module == nil {
		return nil, nil, nil
	}
	defer module.DecRef()

	if summary := moduleAttr(module, "summary"); summary != nil {
		if cpy.PyList_Check(summary) {
			hosts = make([]HostSummary, 0, cpy.PyList_Size(summary))
			for i := 0; i < cpy.PyList_Size(summary); i++ {
				entry := cpy.PyList_GetItem(summary, i) // borrowed
				if !cpy.PyDict_Check(entry) {
					continue
				}
				hosts = append(hosts, HostSummary{
					Host: dictString(entry, "host"),
					TaskCounters: store.TaskCounters{
						Ok:          dictInt(entry, "ok"),
						Changed:     dictInt(entry, "changed"),
						Unreachable: dictInt(entry, "unreachable"),
						Failed:      dictInt(entry, "failed"),
						Skipped:     dictInt(entry, "skipped"),
						Rescued:     dictInt(entry, "rescued"),
						Ignored:     dictInt(entry, "ignored"),
					},
				})
			}
		}
		summary.DecRef()
	}

	if recorded := moduleAttr(module, "results"); recorded != nil {
		if cpy.PyList_Check(recorded) {
			tasks = make([]TaskResult, 0, cpy.PyList_Size(recorded))
			for i := 0; i < cpy.PyList_Size(recorded); i++ {
				entry := cpy.PyList_GetItem(recorded, i) // borrowed
				if !cpy.PyDict_Check(entry) {
					continue
				}
				tasks = append(tasks, TaskResult{
					Task:   dictString(entry, "task"),
					Host:   dictString(entry, "host"),
					Status: dictString(entry, "status"),
					Diff:   dictString(entry, "diff"),
					Error:  dictString(entry, "error"),
				})
			}
		}
		recorded.DecRef()
	}

	errs = readPlaybookLogs(module, "errors")
	return hosts, tasks, errs
}

// readPlaybookLogs converts one of the callback's play-level message lists to
// store records. Each entry has an event name and the emitted text.
func readPlaybookLogs(module *cpy.PyObject, attr string) []store.PlaybookLog {
	entries := moduleAttr(module, attr)
	if entries == nil {
		return nil
	}
	defer entries.DecRef()
	if !cpy.PyList_Check(entries) {
		return nil
	}
	out := make([]store.PlaybookLog, 0, cpy.PyList_Size(entries))
	for i := 0; i < cpy.PyList_Size(entries); i++ {
		entry := cpy.PyList_GetItem(entries, i) // borrowed
		if !cpy.PyDict_Check(entry) {
			continue
		}
		out = append(out, store.PlaybookLog{
			Event:   dictString(entry, "event"),
			Message: dictString(entry, "message"),
		})
	}
	return out
}

// readFacts converts the facts dict collected by the strangsible_facts callback
// into JSON blobs. Errors are non-fatal: a playbook still succeeds even if a
// fact value cannot be represented.
func readFacts() map[string]json.RawMessage {
	module := importStore(factsStoreModule)
	if module == nil {
		return nil
	}
	defer module.DecRef()

	facts := moduleAttr(module, "facts")
	if facts == nil {
		return nil
	}
	defer facts.DecRef()
	if !cpy.PyDict_Check(facts) {
		return nil
	}

	out := make(map[string]json.RawMessage, cpy.PyDict_Size(facts))
	keys := cpy.PyDict_Keys(facts) // new reference
	if keys == nil {
		cpy.PyErr_Clear()
		return out
	}
	defer keys.DecRef()

	for i := 0; i < cpy.PyList_Size(keys); i++ {
		key := cpy.PyList_GetItem(keys, i)      // borrowed
		value := cpy.PyDict_GetItem(facts, key) // borrowed
		converted, ok := pyValue(value, 0)
		if !ok {
			continue
		}
		raw, err := json.Marshal(converted)
		if err != nil {
			continue
		}
		out[pyText(key)] = raw
	}
	return out
}

func importStore(name string) *cpy.PyObject {
	module := cpy.PyImport_ImportModule(name)
	if module == nil {
		cpy.PyErr_Clear()
	}
	return module
}

// moduleAttr returns a new reference to a module attribute, or nil when it is
// absent (with the Python error indicator cleared).
func moduleAttr(module *cpy.PyObject, name string) *cpy.PyObject {
	attr := module.GetAttrString(name)
	if attr == nil {
		cpy.PyErr_Clear()
	}
	return attr
}

// dictGet returns a borrowed reference to a dict value.
func dictGet(dict *cpy.PyObject, key string) *cpy.PyObject {
	value := cpy.PyDict_GetItemString(dict, key)
	if value == nil {
		cpy.PyErr_Clear()
	}
	return value
}

func dictString(dict *cpy.PyObject, key string) string {
	return pyText(dictGet(dict, key))
}

func dictInt(dict *cpy.PyObject, key string) int {
	value := dictGet(dict, key)
	if value == nil || !cpy.PyLong_Check(value) {
		return 0
	}
	n := cpy.PyLong_AsLong(value)
	if cpy.PyErr_Occurred() != nil {
		cpy.PyErr_Clear()
		return 0
	}
	return n
}

// pyText converts a Python object to text. Ansible facts regularly contain
// AnsibleUnsafeText, dates and IP addresses, so unknown types use str().
func pyText(obj *cpy.PyObject) string {
	if obj == nil || obj == cpy.Py_None {
		return ""
	}
	if cpy.PyUnicode_Check(obj) {
		return cpy.PyUnicode_AsUTF8(obj)
	}
	text := obj.Str() // new reference
	if text == nil {
		cpy.PyErr_Clear()
		return ""
	}
	defer text.DecRef()
	return cpy.PyUnicode_AsUTF8(text)
}

// pyValue recursively maps Python values to JSON-representable Go values.
// Sequences and mappings from Ansible results are ordinary Python objects, so
// reading them directly avoids a JSON round-trip on the Python side.
func pyValue(obj *cpy.PyObject, depth int) (any, bool) {
	switch {
	case obj == nil || obj == cpy.Py_None:
		return nil, true
	case depth > maxPyMappingDepth:
		return pyText(obj), true
	case cpy.PyBool_Check(obj):
		return obj.IsTrue() == 1, true
	case cpy.PyLong_Check(obj):
		n := cpy.PyLong_AsLongLong(obj)
		if cpy.PyErr_Occurred() != nil {
			cpy.PyErr_Clear()
			return pyText(obj), true
		}
		return n, true
	case cpy.PyFloat_Check(obj):
		f := cpy.PyFloat_AsDouble(obj)
		if cpy.PyErr_Occurred() != nil {
			cpy.PyErr_Clear()
			return pyText(obj), true
		}
		return f, true
	case cpy.PyUnicode_Check(obj):
		return cpy.PyUnicode_AsUTF8(obj), true
	case cpy.PyDict_Check(obj):
		out := map[string]any{}
		keys := cpy.PyDict_Keys(obj)
		if keys == nil {
			cpy.PyErr_Clear()
			return nil, false
		}
		defer keys.DecRef()
		for i := 0; i < cpy.PyList_Size(keys); i++ {
			key := cpy.PyList_GetItem(keys, i)    // borrowed
			value := cpy.PyDict_GetItem(obj, key) // borrowed
			converted, ok := pyValue(value, depth+1)
			if !ok {
				return nil, false
			}
			out[pyText(key)] = converted
		}
		return out, true
	case cpy.PyList_Check(obj), cpy.PyTuple_Check(obj):
		n := obj.Length()
		if n < 0 {
			cpy.PyErr_Clear()
			return nil, false
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			var item *cpy.PyObject // borrowed
			if cpy.PyList_Check(obj) {
				item = cpy.PyList_GetItem(obj, i)
			} else {
				item = cpy.PyTuple_GetItem(obj, i)
			}
			converted, ok := pyValue(item, depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, converted)
		}
		return out, true
	default:
		return pyText(obj), true
	}
}
