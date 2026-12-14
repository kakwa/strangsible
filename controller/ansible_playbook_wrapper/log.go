package ansible_playbook_wrapper

import (
	"github.com/kakwa/strangsible/model"
	"go.uber.org/zap/zapcore"
)

// playbookLogArray renders Ansible's play-level messages as structured log
// fields instead of flattening them into a single string.
type playbookLogArray []store.PlaybookLog

func (logs playbookLogArray) MarshalLogArray(enc zapcore.ArrayEncoder) error {
	for _, entry := range logs {
		if err := enc.AppendObject(playbookLogObject(entry)); err != nil {
			return err
		}
	}
	return nil
}

type playbookLogObject store.PlaybookLog

func (entry playbookLogObject) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("event", entry.Event)
	enc.AddString("message", entry.Message)
	return nil
}

// taskHostResult is one host's outcome for a task. Ansible records one result
// per loop item; Items records how many of those results were folded together
// so a host appears only once per task in the log.
type taskHostResult struct {
	Host   string
	Status string
	Diff   string
	Error  string
	Items  int
}

// taskHostArray renders the outcomes of one task across hosts as structured
// objects, so each status stays attached to the host it belongs to.
type taskHostArray []taskHostResult

func (results taskHostArray) MarshalLogArray(enc zapcore.ArrayEncoder) error {
	for _, result := range results {
		if err := enc.AppendObject(taskHostObject(result)); err != nil {
			return err
		}
	}
	return nil
}

type taskHostObject taskHostResult

func (result taskHostObject) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("host", result.Host)
	enc.AddString("status", result.Status)
	if result.Diff != "" {
		enc.AddString("diff", result.Diff)
	}
	if result.Error != "" {
		enc.AddString("error", result.Error)
	}
	if result.Items > 1 {
		enc.AddInt("items", result.Items)
	}
	return nil
}

// aggregateTaskHosts folds the per-item results of a task into one outcome per
// host, keeping host order. A failure wins over changed, then ok, then skipped,
// so a loop where any item failed is reported as failed for that host.
func aggregateTaskHosts(results []TaskResult) taskHostArray {
	out := make(taskHostArray, 0, len(results))
	byHost := make(map[string]int, len(results))
	for _, r := range results {
		i, ok := byHost[r.Host]
		if !ok {
			i = len(out)
			byHost[r.Host] = i
			out = append(out, taskHostResult{Host: r.Host, Status: r.Status})
		}
		agg := &out[i]
		agg.Items++
		if agg.Diff == "" {
			agg.Diff = r.Diff
		}
		if agg.Error == "" {
			agg.Error = r.Error
		}
		status := r.Status
		if r.Error != "" && statusRank(status) < statusRank("failed") {
			status = "failed"
		}
		if statusRank(status) > statusRank(agg.Status) {
			agg.Status = status
		}
	}
	return out
}

func statusRank(status string) int {
	switch status {
	case "failed", "unreachable":
		return 4
	case "changed":
		return 3
	case "ok":
		return 2
	case "skipped":
		return 1
	default:
		return 0
	}
}
