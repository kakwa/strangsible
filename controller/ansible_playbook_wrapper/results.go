// This file holds a playbook run's structured results, mapping the Python
// objects recorded by the callbacks into Go values; no output text is parsed.
package ansible_playbook_wrapper

import (
	"encoding/json"

	cpy "go.nhat.io/cpy/v3"

	"github.com/kakwa/strangsible/controller/jobprotocol"
	"github.com/kakwa/strangsible/model"
)

const (
	factsStoreModule   = "strangsible_facts_store"
	resultsStoreModule = "strangsible_results_store"
	maxPyMappingDepth  = 32
)

// TaskResult and HostSummary are the worker-side names of the jobprotocol
// wire types; the aliases keep the RPC schema from drifting between sides.
type (
	TaskResult  = jobprotocol.TaskOutcome
	HostSummary = jobprotocol.HostCounters
)

// Result is a playbook run's outcome: ExitCode from the process, Hosts/Tasks/
// Errors/Facts from callback objects, DisplayTail for diagnosing failures.
type Result struct {
	ExitCode    int                        `json:"exit_code"`
	DisplayTail string                     `json:"display_tail,omitempty"`
	Facts       map[string]json.RawMessage `json:"facts,omitempty"`
	Hosts       []HostSummary              `json:"hosts,omitempty"`
	Tasks       []TaskResult               `json:"tasks,omitempty"`
	Errors      []store.PlaybookLog        `json:"errors,omitempty"`
}

// readResults converts the task results, per-host recap and playbook-level
// errors recorded by the strangsible_results callback into Go structs.
func readResults() (hosts []HostSummary, tasks []TaskResult, errs []store.PlaybookLog) {
	module := importStore(resultsStoreModule)
	if module == nil {
		return nil, nil, nil
	}
	defer module.DecRef()

	hosts = readDictList(module, "summary", func(e *cpy.PyObject) HostSummary {
		return HostSummary{
			Host: dictString(e, "host"),
			TaskCounters: store.TaskCounters{
				Ok:          dictInt(e, "ok"),
				Changed:     dictInt(e, "changed"),
				Unreachable: dictInt(e, "unreachable"),
				Failed:      dictInt(e, "failed"),
				Skipped:     dictInt(e, "skipped"),
				Rescued:     dictInt(e, "rescued"),
				Ignored:     dictInt(e, "ignored"),
			},
		}
	})
	tasks = readDictList(module, "results", func(e *cpy.PyObject) TaskResult {
		return TaskResult{
			Task:   dictString(e, "task"),
			Host:   dictString(e, "host"),
			Status: dictString(e, "status"),
			Diff:   dictString(e, "diff"),
			Error:  dictString(e, "error"),
		}
	})
	errs = readDictList(module, "errors", func(e *cpy.PyObject) store.PlaybookLog {
		return store.PlaybookLog{
			Event:   dictString(e, "event"),
			Message: dictString(e, "message"),
		}
	})
	return hosts, tasks, errs
}

// readDictList converts the callback's list of dicts under attr into Go
// values, skipping malformed entries so a callback problem cannot fail a run.
func readDictList[T any](module *cpy.PyObject, attr string, convert func(*cpy.PyObject) T) []T {
	list := moduleAttr(module, attr)
	if list == nil {
		return nil
	}
	defer list.DecRef()
	if !cpy.PyList_Check(list) {
		return nil
	}
	out := make([]T, 0, cpy.PyList_Size(list))
	for i := 0; i < cpy.PyList_Size(list); i++ {
		entry := cpy.PyList_GetItem(list, i) // borrowed
		if !cpy.PyDict_Check(entry) {
			continue
		}
		out = append(out, convert(entry))
	}
	return out
}

// readFacts converts the strangsible_facts callback's facts dict into JSON
// blobs; errors are non-fatal, a playbook still succeeds.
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

// pyValue recursively maps Python values to JSON-representable Go values,
// reading sequences and mappings directly to avoid a JSON round-trip.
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
