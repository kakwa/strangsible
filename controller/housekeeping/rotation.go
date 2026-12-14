package housekeeping

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// rotationInterval is the fixed cadence of the automatic secret-rotation
// pass. The pass itself is always on: whether anything rotates or alerts is
// decided per secret by its own rotation setting.
const rotationInterval = time.Hour

// NewRotation returns the task that performs the automatic secret-rotation
// pass and the silence check. The pass rotates every versioned secret whose
// next scheduled rotation is due and raises the secret.silent alert for
// versioned secrets whose own rotation.silence window has elapsed. Events
// are structured log entries with an "event" field: there is no separate
// notification system in the codebase.
func NewRotation(st store.Store, logger *zap.Logger) *Task {
	sugar := logging.Sugar(logger)
	return newTask(rotationInterval, true, func(ctx context.Context) {
		now := time.Now().UTC()

		// --- rotation pass -------------------------------------------------
		due, err := st.ListDueRotations(ctx, now)
		if err != nil {
			sugar.Warnw("rotation scan failed", "error", err)
		} else {
			for _, r := range due {
				res, err := st.RotateSecret(ctx, r.ProjectID, r.Name, store.RotateOptions{})
				if err != nil {
					sugar.Warnw("secret rotation failed", "secret", r.Name, "error", err)
					continue
				}
				proj, _ := st.ProjectName(ctx, r.ProjectID)
				switch res.Status {
				case store.RotateApplied:
					kv := []any{"project", proj, "secret", r.Name, "version", res.UUID}
					if res.Evicted != "" {
						kv = append(kv, "evicted", res.Evicted)
					}
					if res.Forced {
						// max_defer elapsed: the in-use version was evicted
						// anyway.
						sugar.Warnw("event", eventKV("rotation.forced", kv...)...)
					}
					sugar.Infow("event", eventKV("secret.rotated", kv...)...)
				case store.RotateDeferred:
					sugar.Infow("event", "event", "rotation.deferred",
						"project", proj, "secret", r.Name,
						"deferred", res.Deferred.String())
				}
			}
		}

		// --- silence pass --------------------------------------------------
		// Each secret carries its own silence window in its rotation
		// setting; CheckSilence only returns the secrets whose window has
		// elapsed, so there is nothing to gate here.
		quiet, err := st.CheckSilence(ctx, now)
		if err != nil {
			sugar.Warnw("silence scan failed", "error", err)
			return
		}
		for _, q := range quiet {
			proj, _ := st.ProjectName(ctx, q.ProjectID)
			sugar.Warnw("event", "event", "secret.silent",
				"project", proj, "secret", q.Name, "quiet_for", q.SilentFor.String())
		}
	})
}

// eventKV builds the key/value list for one event log entry: the "event"
// field carries the event name, followed by the given pairs. The list is
// returned whole and expanded at the call site, so the entry's fields stay
// flat.
func eventKV(name string, pairs ...any) []any {
	out := make([]any, 0, len(pairs)+2)
	out = append(out, "event", name)
	out = append(out, pairs...)
	return out
}
