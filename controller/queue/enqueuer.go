package queue

import (
	"context"

	"github.com/google/uuid"
)

// RunEnqueuer accepts a request to run one playbook now by enqueueing a River job; it is the narrow queue view the API
// layer and the scheduler use, implemented by Client.
type RunEnqueuer interface {
	EnqueueRun(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) (string, error)
}

// RunCanceler cancels an in-flight River job by its job ID; implemented by Client.
type RunCanceler interface {
	CancelRun(ctx context.Context, jobID string) error
}
