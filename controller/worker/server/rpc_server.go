package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/kakwa/strangsible/controller/worker/protocol"
	"github.com/kakwa/strangsible/utils/logging"
	"go.uber.org/zap"
)

// Handler is implemented by the worker process, which owns the interpreter
// that actually runs playbooks. Ping is answered by the protocol itself.
type Handler interface {
	RunPlaybook(protocol.RunArgs, func(protocol.StreamEvent)) protocol.RunReply
}

// NewRPCServer builds the HTTP handler serving liveness probes (/ping) and
// streaming playbook execution (/run, NDJSON) over the worker's unix socket.
func NewRPCServer(h Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.PingReply{OK: true})
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		var args protocol.RunArgs
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			http.Error(w, fmt.Sprintf("decode run args: %v", err), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		_ = rc.Flush()

		var (
			mu     sync.Mutex
			broken bool
		)
		writeEvent := func(ev protocol.StreamEvent) {
			mu.Lock()
			defer mu.Unlock()
			if broken {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				return
			}
			if _, err := w.Write(append(data, '\n')); err != nil {
				broken = true
				return
			}
			if err := rc.Flush(); err != nil {
				broken = true
			}
		}

		reply := h.RunPlaybook(args, writeEvent)
		writeEvent(protocol.StreamEvent{Type: protocol.EventResult, Reply: &reply})
	})
	return mux
}

// Serve serves handler on the unix socket at path until ctx is canceled;
// in-flight calls are given up to stopTimeout to finish before connections close.
func Serve(ctx context.Context, path string, handler http.Handler, logger *zap.Logger, stopTimeout time.Duration) error {
	lis, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", path, err)
	}

	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveDone := make(chan struct{})
	defer close(serveDone)
	go func() { //nolint:gosec // G118: ctx is canceled by the time shutdown runs
		select {
		case <-ctx.Done():
			if stopTimeout <= 0 {
				_ = httpSrv.Close()
				return
			}
			shutdownCtx, cancel := context.WithTimeout(context.Background(), stopTimeout)
			defer cancel()
			if err := httpSrv.Shutdown(shutdownCtx); err != nil {
				_ = httpSrv.Close()
			}
		case <-serveDone:
		}
	}()

	logging.WithComponent(logger, logging.ComponentWorker).Infow("worker serving", "socket", path)

	err = httpSrv.Serve(lis)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("serve on %q: %w", path, err)
}
