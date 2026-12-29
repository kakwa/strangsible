package controller

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/controller/jobqueue"
	"github.com/kakwa/strangsible/model"
	"go.uber.org/zap"
)

// RunRequest describes a run to trigger: the project/playbook pair plus the
// manual trigger's optional comment, limit and check flag.
type RunRequest struct {
	Project  string
	Playbook string
	Comment  string
	Limit    string
	Check    bool
}

// TriggerRun creates a queued run record, enqueues the playbook job and stores the job ID on the record. When a run of the pair
// is in flight the record is dropped and jobqueue.ErrRunInFlight is returned unchanged, so the caller decides how to answer.
func TriggerRun(ctx context.Context, st store.Store, enq jobqueue.RunEnqueuer, req RunRequest, lg *zap.SugaredLogger) (store.RunRecord, error) {
	record := store.RunRecord{
		Project:  req.Project,
		Playbook: req.Playbook,
		Limit:    req.Limit,
		Check:    req.Check,
		State:    store.RunStateQueued,
	}
	// Link the run to its project row so deleting the project removes the
	// run history; a missing row falls back to CreateRun's placeholder.
	if id, err := st.ProjectID(ctx, req.Project); err == nil {
		record.ProjectID = &id
	}
	if err := st.CreateRun(ctx, &record); err != nil {
		return record, err
	}
	jobID, err := enq.EnqueueRun(ctx, req.Project, req.Playbook, record.ID, req.Check)
	if err != nil {
		if errors.Is(err, jobqueue.ErrRunInFlight) {
			// The record was reserved for a job that will never run. Drop
			// it: retention pruning keeps queued runs forever.
			dropOrphanedRun(ctx, st, lg, record.ID)
		}
		return record, err
	}
	record.JobID = jobID
	if err := st.UpdateRun(ctx, record); err != nil && lg != nil {
		lg.Warnw("failed to store job ID for run", "run", record.ID, "error", err)
	}
	return record, nil
}

// dropOrphanedRun removes a run record whose queued job was never inserted. A failure only leaves a queued record behind; it
// must not mask the error the caller is answering with.
func dropOrphanedRun(ctx context.Context, st store.Store, lg *zap.SugaredLogger, runID uuid.UUID) {
	if err := st.DeleteRun(ctx, runID); err != nil && !errors.Is(err, store.ErrNotFound) && lg != nil {
		lg.Warnw("failed to drop run record of a rejected run", "run", runID, "error", err)
	}
}
