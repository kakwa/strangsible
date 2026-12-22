package jobmanager

import (
	"context"

	"errors"
	"fmt"
	"github.com/kakwa/strangsible/controller/jobprotocol"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"time"

	ansible "github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
)

const (
	pingMethod = jobprotocol.ServiceName + ".Ping"
	runMethod  = jobprotocol.ServiceName + ".RunPlaybook"
)

// Client is one JSON-RPC client talking to a worker process over its unix
// socket. rpc.Client supports concurrent calls and serializes their writes.
type Client struct {
	client *rpc.Client
}

// Dial connects to the worker on the unix socket at path, waiting until the socket exists and accepts connections;
// it deliberately does not Ping, so an unresponsive worker still yields a client for the supervisor to probe and kill.
func Dial(ctx context.Context, path string) (*Client, error) {
	if err := waitForSocket(ctx, path); err != nil {
		return nil, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := dialSocket(waitCtx, path)
	if err != nil {
		return nil, fmt.Errorf("wait for worker %q: %w", path, err)
	}

	return &Client{
		client: rpc.NewClientWithCodec(jsonrpc.NewClientCodec(conn)),
	}, nil
}

// waitForSocket polls until the socket file appears or ctx is done.
func waitForSocket(ctx context.Context, path string) error {
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("stat socket %q: %w", path, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for socket %q: %w", path, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// dialSocket polls until the worker's socket accepts a connection. The
// socket may be bound slightly before the worker starts serving.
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

// call runs one RPC and stops waiting when the ctx is done; net/rpc has no context-aware Call, so a done channel
// provides the cancellation — a late reply is ignored and the connection stays usable.
func (c *Client) call(ctx context.Context, method string, args, reply any) error {
	done := make(chan *rpc.Call, 1)
	call := c.client.Go(method, args, reply, done)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return call.Error
	}
}

// Ping checks that the worker is alive and ready.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var reply jobprotocol.PingReply
	if err := c.call(ctx, pingMethod, jobprotocol.PingArgs{}, &reply); err != nil {
		return err
	}
	if !reply.OK {
		return errors.New("worker ping: not ok")
	}
	return nil
}

// RunPlaybook dispatches one playbook to the worker and returns its result, including the structured recap and task
// results. Cancelling ctx stops waiting; the worker finishes the run first, so the next run cannot overlap it.
func (c *Client) RunPlaybook(ctx context.Context, project, scope, workingDir string, externalFacts bool, args ...string) (ansible.Result, error) {
	var reply jobprotocol.RunReply
	err := c.call(ctx, runMethod, jobprotocol.RunArgs{
		Project:       project,
		Scope:         scope,
		WorkingDir:    workingDir,
		Args:          args,
		ExternalFacts: externalFacts,
	}, &reply)
	if err != nil {
		return ansible.Result{}, fmt.Errorf("run playbook on worker: %w", err)
	}

	result := ansible.Result{
		ExitCode:    reply.ExitCode,
		DisplayTail: reply.DisplayTail,
		Facts:       reply.Facts,
		Errors:      reply.Errors,
		Hosts:       reply.Hosts,
		Tasks:       reply.Tasks,
	}
	if reply.Error != "" {
		return result, errors.New(reply.Error)
	}
	return result, nil
}

// Close closes the connection to the worker.
func (c *Client) Close() error {
	return c.client.Close()
}
