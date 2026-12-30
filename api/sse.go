package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	store "github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// SSE stream intervals. Package variables so tests can shorten them.
var (
	ssePollInterval      = 500 * time.Millisecond
	sseKeepaliveInterval = 15 * time.Second
)

// wantsSSE reports whether the request asks for a Server-Sent Events stream,
// either explicitly via the `sse` query parameter (?sse=true / ?sse) or via
// HTTP content negotiation (Accept: text/event-stream).
func wantsSSE(r *http.Request) (bool, error) {
	q := r.URL.Query()
	if q.Has("sse") {
		raw := strings.TrimSpace(q.Get("sse"))
		if raw == "" {
			return true, nil
		}
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return false, probInvalidRequest.new(fmt.Sprintf("invalid sse parameter %q", raw))
		}
		return v, nil
	}
	return acceptsEventStream(r.Header.Get("Accept")), nil
}

// acceptsEventStream reports whether an HTTP Accept header explicitly lists
// text/event-stream with a non-zero quality weight.
func acceptsEventStream(accept string) bool {
	for _, part := range strings.Split(accept, ",") {
		media, params, _ := strings.Cut(part, ";")
		if strings.ToLower(strings.TrimSpace(media)) != "text/event-stream" {
			continue
		}
		if hasZeroQuality(params) {
			continue
		}
		return true
	}
	return false
}

func hasZeroQuality(params string) bool {
	for _, param := range strings.Split(params, ";") {
		k, v, ok := strings.Cut(param, "=")
		if !ok || strings.ToLower(strings.TrimSpace(k)) != "q" {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil && q <= 0 {
			return true
		}
	}
	return false
}

// sseAfterID resolves the starting task cursor from the optional `after` query
// parameter and the standard SSE `Last-Event-ID` header, taking the maximum so
// automatic EventSource reconnects never replay already-delivered tasks.
func sseAfterID(r *http.Request) (uint64, error) {
	var after uint64
	if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, probInvalidRequest.new(fmt.Sprintf("invalid after parameter %q", raw))
		}
		after = n
	}
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil && n > after {
			after = n
		}
	}
	return after, nil
}

// isTerminalRunState reports whether a run has left the in-flight states
// (queued/running) and will emit no further tasks.
func isTerminalRunState(state string) bool {
	return state != store.RunStateQueued && state != store.RunStateRunning
}

// streamRun serves one run (and optionally its aggregate metadata updates) as
// Server-Sent Events until the run reaches a terminal state, the client
// disconnects, or the server shuts down.
//
// Events emitted:
//   - "run":  runMeta JSON on connect and whenever metadata changes (when includeRun is true)
//   - "task": TaskRunRecord JSON with SSE id=<task.ID> for each recorded task (filtered by host)
//   - "done": final runMeta JSON once the run is terminal and all tasks are flushed
func (s *Server) streamRun(c *echo.Context, run store.RunRecord, host string, includeRun bool) error {
	r := c.Request()
	afterID, err := sseAfterID(r)
	if err != nil {
		return err
	}

	ctx := r.Context()
	// Subscribe before re-reading the run so no state transition or task write
	// can slip between the initial snapshot and the event loop.
	updates, unsub := s.ctl.Store.SubscribeRun(run.ID)
	defer unsub()

	current, err := s.ctl.Store.Run(ctx, run.ID)
	if err != nil {
		return mapErr(err, store.ErrNotFound, probUnknownRun.new(fmt.Sprintf("unknown run %s", run.ID)))
	}

	w := c.Response()
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	h.Add("Vary", "Accept")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	// Clear any write deadline so long-running playbooks can stream cleanly.
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.Flush()

	lastTaskID := afterID
	lastRunJSON := ""
	lastCurrentTask := ""

	emitState := func(cur store.RunRecord) (bool, error) {
		var metaBytes []byte
		if includeRun || isTerminalRunState(cur.State) {
			var merr error
			metaBytes, merr = json.Marshal(newRunMeta(cur))
			if merr != nil {
				return true, merr
			}
		}
		if includeRun && string(metaBytes) != lastRunJSON {
			if err := writeSSEEvent(w, rc, "", "run", metaBytes); err != nil {
				return true, err
			}
			lastRunJSON = string(metaBytes)
		}

		tasks, terr := s.ctl.Store.RunTasksAfter(ctx, cur.ID, lastTaskID)
		if terr != nil {
			return true, terr
		}
		for _, task := range tasks {
			if task.ID > lastTaskID {
				lastTaskID = task.ID
			}
			if host != "" && task.Host != host {
				continue
			}
			data, merr := json.Marshal(task)
			if merr != nil {
				return true, merr
			}
			if err := writeSSEEvent(w, rc, strconv.FormatUint(task.ID, 10), "task", data); err != nil {
				return true, err
			}
		}

		if !includeRun && !isTerminalRunState(cur.State) && cur.CurrentTask != "" && cur.CurrentTask != lastCurrentTask {
			data, merr := json.Marshal(struct {
				Task string `json:"task"`
			}{Task: cur.CurrentTask})
			if merr != nil {
				return true, merr
			}
			if err := writeSSEEvent(w, rc, "", "task_start", data); err != nil {
				return true, err
			}
			lastCurrentTask = cur.CurrentTask
		}

		if isTerminalRunState(cur.State) {
			if err := writeSSEEvent(w, rc, "", "done", metaBytes); err != nil {
				return true, err
			}
			return true, nil
		}
		return false, nil
	}

	if done, err := emitState(current); done || err != nil {
		return nil
	}

	pollTicker := time.NewTicker(ssePollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(sseKeepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.stopCh:
			return nil
		case <-keepaliveTicker.C:
			if err := writeSSEComment(w, rc, "keepalive"); err != nil {
				return nil
			}
			continue
		case <-updates:
		case <-pollTicker.C:
		}

		updated, err := s.ctl.Store.Run(ctx, run.ID)
		if err != nil {
			return nil
		}
		if done, err := emitState(updated); done || err != nil {
			return nil
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, rc *http.ResponseController, id, event string, data []byte) error {
	var b strings.Builder
	if id != "" {
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteByte('\n')
	}
	if event != "" {
		b.WriteString("event: ")
		b.WriteString(event)
		b.WriteByte('\n')
	}
	b.WriteString("data: ")
	b.Write(data)
	b.WriteString("\n\n")
	if _, err := w.Write([]byte(b.String())); err != nil {
		return err
	}
	return rc.Flush()
}

func writeSSEComment(w http.ResponseWriter, rc *http.ResponseController, comment string) error {
	if _, err := fmt.Fprintf(w, ": %s\n\n", comment); err != nil {
		return err
	}
	return rc.Flush()
}
