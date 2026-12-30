package ansible_playbook_wrapper

// taskHostResult is one host's outcome for a task. Items counts how many
// per-loop-item results were folded so a host appears once per task.
type taskHostResult struct {
	Host   string `json:"host"`
	Status string `json:"status"`
	Diff   string `json:"diff,omitempty"`
	Error  string `json:"error,omitempty"`
	Items  int    `json:"items,omitempty"`
}

// aggregateTaskHosts folds per-item results into one outcome per host, keeping
// order; failure wins over changed, then ok, then skipped.
func aggregateTaskHosts(results []TaskResult) []taskHostResult {
	out := make([]taskHostResult, 0, len(results))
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
