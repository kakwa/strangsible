package playbook

import (
	store "github.com/kakwa/strangsible/model"
	"go.uber.org/zap/zapcore"
)

type logArray[T zapcore.ObjectMarshaler] []T

func (a logArray[T]) MarshalLogArray(enc zapcore.ArrayEncoder) error {
	for _, item := range a {
		if err := enc.AppendObject(item); err != nil {
			return err
		}
	}
	return nil
}

func playbookLogsMarshaler(logs []store.PlaybookLog) zapcore.ArrayMarshalerFunc {
	return func(enc zapcore.ArrayEncoder) error {
		for _, e := range logs {
			if err := enc.AppendObject(zapcore.ObjectMarshalerFunc(func(oe zapcore.ObjectEncoder) error {
				oe.AddString("event", e.Event)
				oe.AddString("message", e.Message)
				return nil
			})); err != nil {
				return err
			}
		}
		return nil
	}
}

// taskHostResult is one host's outcome for a task. Items counts how many
// per-loop-item results were folded so a host appears once per task.
type taskHostResult struct {
	Host   string
	Status string
	Diff   string
	Error  string
	Items  int
}

func (r taskHostResult) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("host", r.Host)
	enc.AddString("status", r.Status)
	if r.Diff != "" {
		enc.AddString("diff", r.Diff)
	}
	if r.Error != "" {
		enc.AddString("error", r.Error)
	}
	if r.Items > 1 {
		enc.AddInt("items", r.Items)
	}
	return nil
}

// aggregateTaskHosts folds per-item results into one outcome per host, keeping
// order; failure wins over changed, then ok, then skipped.
func aggregateTaskHosts(results []TaskResult) logArray[taskHostResult] {
	out := make(logArray[taskHostResult], 0, len(results))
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
