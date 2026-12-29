package jobqueue

import (
	"context"

	"github.com/google/uuid"
)

// RunEnqueuer accepts a request to run one playbook now by enqueueing a River job; it is the narrow queue view the API
// layer and the scheduler use, implemented by Client.
type RunEnqueuer interface {
	EnqueueRun(ctx context.Context, project, playbook string, runID uuid.UUID, check bool) (string, error)
}
