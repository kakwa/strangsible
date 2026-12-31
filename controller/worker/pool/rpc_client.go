package pool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/controller/worker/protocol"
)

const (
	pingURL = "http://worker/ping"
	runURL  = "http://worker/run"
)

// Client talks to one worker process over its unix socket using HTTP/NDJSON.
// Concurrent calls (such as Ping alongside a streaming RunPlaybook) use
// independent pooled unix connections.
type Client struct {
	transport *http.Transport
	http      *http.Client
}

// Dial connects to the worker on the unix socket at path, waiting until the socket exists and accepts connections;
// it deliberately does not Ping, so an unresponsive worker still yields a client for the supervisor to probe and kill.
func Dial(ctx context.Context, path string) (*Client, error) {
	conn, err := dialSocket(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("wait for worker %q: %w", path, err)
	}
	_ = conn.Close()

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dctx, "unix", path)
		},
	}
	return &Client{
		transport: tr,
		http:      &http.Client{Transport: tr},
	}, nil
}

// dialSocket polls until the worker's unix socket exists and accepts a connection.
func dialSocket(ctx context.Context, path string) (net.Conn, error) {
	for {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Ping checks that the worker is alive and ready.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pingURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("worker ping: HTTP %d", resp.StatusCode)
	}
	var reply protocol.PingReply
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return fmt.Errorf("worker ping: decode reply: %w", err)
	}
	if !reply.OK {
		return errors.New("worker ping: not ok")
	}
	return nil
}

// RunPlaybook dispatches one playbook to the worker, delivering task start and
// completion events to onEvent as they stream back, and returns the final
// structured result. Cancelling ctx stops waiting; the worker finishes the run
// first, so the next run cannot overlap it.
func (c *Client) RunPlaybook(ctx context.Context, project, scope, workingDir string, env map[string]string, externalFacts bool, onEvent func(protocol.StreamEvent), args ...string) (protocol.Result, error) {
	body, err := json.Marshal(protocol.RunArgs{
		Project:       project,
		Scope:         scope,
		WorkingDir:    workingDir,
		Args:          args,
		Env:           env,
		ExternalFacts: externalFacts,
	})
	if err != nil {
		return protocol.Result{}, fmt.Errorf("encode run args: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, runURL, bytes.NewReader(body))
	if err != nil {
		return protocol.Result{}, fmt.Errorf("build worker request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return protocol.Result{}, fmt.Errorf("run playbook on worker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return protocol.Result{}, fmt.Errorf("run playbook on worker: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}

	reader := bufio.NewReader(resp.Body)
	for {
		line, rerr := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var ev protocol.StreamEvent
			if jerr := json.Unmarshal(line, &ev); jerr != nil {
				return protocol.Result{}, fmt.Errorf("run playbook on worker: decode stream event: %w", jerr)
			}
			switch ev.Type {
			case protocol.EventTaskStart:
				if onEvent != nil && ev.TaskStart != nil {
					onEvent(ev)
				}
			case protocol.EventTask:
				if onEvent != nil && ev.Task != nil {
					onEvent(ev)
				}
			case protocol.EventResult:
				if ev.Reply == nil {
					return protocol.Result{}, errors.New("run playbook on worker: empty result frame")
				}
				if ev.Reply.Error != "" {
					return ev.Reply.Result, errors.New(ev.Reply.Error)
				}
				return ev.Reply.Result, nil
			}
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return protocol.Result{}, fmt.Errorf("run playbook on worker: %w", ctx.Err())
			}
			if errors.Is(rerr, io.EOF) {
				return protocol.Result{}, errors.New("run playbook on worker: stream ended without result")
			}
			return protocol.Result{}, fmt.Errorf("run playbook on worker: %w", rerr)
		}
	}
}

// Close closes idle connections to the worker.
func (c *Client) Close() error {
	c.transport.CloseIdleConnections()
	return nil
}
