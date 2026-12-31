package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kakwa/strangsible/controller/worker/pool"
	"github.com/kakwa/strangsible/controller/worker/protocol"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

func TestJobWorker(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JobWorker Suite")
}

// fakeFactsProvider is an ExternalFactsProvider with a fixed host list, so
// injectExternalFacts can be exercised without a database.
type fakeFactsProvider struct {
	hosts []store.HostRecord
	err   error
}

func (f fakeFactsProvider) ListHosts(ctx context.Context) ([]store.HostRecord, error) {
	return f.hosts, f.err
}

var _ = Describe("injectExternalFacts", func() {
	It("fails when the worker has no facts store", func() {
		s := &Server{scratch: GinkgoT().TempDir()}
		_, cleanup, err := s.injectExternalFacts(protocol.RunArgs{Project: "home", ExternalFacts: true}, []string{})
		defer cleanup()
		Expect(err).To(HaveOccurred())
	})

	It("adds nothing when the project has no stored facts", func() {
		s := &Server{
			scratch: GinkgoT().TempDir(),
			facts: fakeFactsProvider{hosts: []store.HostRecord{
				{Project: "home", Name: "web1"},                                // no facts at all
				{Project: "home", Name: "db1", Facts: json.RawMessage("null")}, // explicit null
			}},
		}
		base := []string{"-i", "inventory", "site.yml"}
		got, cleanup, err := s.injectExternalFacts(protocol.RunArgs{Project: "home", ExternalFacts: true}, base)
		defer cleanup()
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(HaveLen(len(base)))
		Expect(got[len(got)-1]).To(Equal("site.yml"))
		Expect(dirEntries(GinkgoT(), s.scratch)).To(BeEmpty())
	})

	It("collects every host's facts under the external_fact variable", func() {
		scratch := GinkgoT().TempDir()
		s := &Server{
			scratch: scratch,
			facts: fakeFactsProvider{hosts: []store.HostRecord{
				{Project: "home", Name: "web1", Facts: json.RawMessage(`{"monitoring_url":"http://web1:9100"}`)},
				{Project: "home", Name: "db1", Facts: json.RawMessage(`{"db":"postgres"}`)},
				{Project: "edge", Name: "edge1", Facts: json.RawMessage(`{"should_be":"skipped"}`)}, // other project
				{Project: "home", Name: "null1", Facts: json.RawMessage("null")},                    // null facts
			}},
		}
		base := []string{"-i", "inventory", "site.yml"}
		got, cleanup, err := s.injectExternalFacts(protocol.RunArgs{Project: "home", ExternalFacts: true}, base)
		Expect(err).ToNot(HaveOccurred())

		// The args are the base plus a trailing --extra-vars @<file>.
		wantPrefix := len(base)
		Expect(got).To(HaveLen(wantPrefix + 2))
		Expect(got[wantPrefix]).To(Equal("--extra-vars"))
		filePath := strings.TrimPrefix(got[wantPrefix+1], "@")
		Expect(filePath).To(HavePrefix(scratch))

		// The file is private (0600).
		fi, err := os.Stat(filePath)
		Expect(err).ToNot(HaveOccurred())
		Expect(fi.Mode().Perm()).To(Equal(os.FileMode(0o600)))

		// The payload is keyed by host name under the external_fact variable.
		raw, err := os.ReadFile(filePath)
		Expect(err).ToNot(HaveOccurred())
		var decoded struct {
			ExternalFact map[string]map[string]string `json:"external_fact"`
		}
		Expect(json.Unmarshal(raw, &decoded)).To(Succeed())
		facts := decoded.ExternalFact
		Expect(facts).To(HaveLen(2))
		Expect(facts["web1"]["monitoring_url"]).To(Equal("http://web1:9100"))
		Expect(facts["db1"]["db"]).To(Equal("postgres"))
		Expect(facts).ToNot(HaveKey("edge1")) // other project
		Expect(facts).ToNot(HaveKey("null1")) // null facts

		// Cleanup removes the file.
		cleanup()
		_, err = os.Stat(filePath)
		Expect(os.IsNotExist(err)).To(BeTrue())
	})

	It("surfaces a provider failure as an injection error", func() {
		s := &Server{
			scratch: GinkgoT().TempDir(),
			facts:   fakeFactsProvider{err: os.ErrNotExist},
		}
		_, cleanup, err := s.injectExternalFacts(protocol.RunArgs{Project: "home", ExternalFacts: true}, []string{})
		defer cleanup()
		Expect(err).To(HaveOccurred())
	})
})

// dirEntries returns the file names in dir (for asserting on the scratch dir).
func dirEntries(t GinkgoTInterface, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read scratch dir: %v", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// Client is the manager-side RPC client used to exercise this server.
type Client = pool.Client

type testHandler struct {
	run func(protocol.RunArgs, func(protocol.StreamEvent)) protocol.RunReply
}

func (h testHandler) RunPlaybook(args protocol.RunArgs, onEvent func(protocol.StreamEvent)) protocol.RunReply {
	return h.run(args, onEvent)
}

// startServer serves a protocol handler on a private unix socket and returns
// a client connected to it.
func startServer(t GinkgoTInterface, h Handler) *Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := Serve(ctx, path, NewRPCServer(h), zap.NewNop(), time.Second); err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()

	cli, err := pool.Dial(ctx, path)
	if err != nil {
		cancel()
		<-done
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	return cli
}

var _ = Describe("RPCServer", func() {
	It("round-trips a playbook run and streams task start and outcomes before completion", func() {
		var got protocol.RunArgs
		task1Seen := make(chan struct{})
		release := make(chan struct{})
		t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
		cli := startServer(GinkgoT(), testHandler{run: func(args protocol.RunArgs, emit func(protocol.StreamEvent)) protocol.RunReply {
			got = args
			emit(protocol.StreamEvent{Type: protocol.EventTaskStart, TaskStart: &protocol.TaskStart{Task: "Write marker", StartedAt: t1}})
			emit(protocol.StreamEvent{Type: protocol.EventTask, Task: &protocol.TaskOutcome{Task: "Write marker", Host: "web1", Status: "changed", Diff: "+new", FinishedAt: t1}})
			<-release
			return protocol.RunReply{
				Result: protocol.Result{
					ExitCode:    7,
					DisplayTail: "ERROR! the playbook could not be found",
					Facts:       map[string]json.RawMessage{"host": json.RawMessage(`{"ok":true}`)},
					Hosts:       []protocol.HostCounters{{Host: "web1", TaskCounters: store.TaskCounters{Changed: 1}}},
					Tasks:       []protocol.TaskOutcome{{Task: "Write marker", Host: "web1", Status: "changed", Diff: "+new", FinishedAt: t1}},
				},
			}
		}})

		Expect(cli.Ping(context.Background())).To(Succeed())

		var (
			startedTasks []string
			streamed     []protocol.TaskOutcome
		)
		done := make(chan struct{})
		var result protocol.Result
		var err error
		go func() {
			defer close(done)
			result, err = cli.RunPlaybook(context.Background(), "home", "home/ping", "/work", map[string]string{"FOO": "bar"}, false, func(ev protocol.StreamEvent) {
				switch ev.Type {
				case protocol.EventTaskStart:
					startedTasks = append(startedTasks, ev.TaskStart.Task)
				case protocol.EventTask:
					streamed = append(streamed, *ev.Task)
					close(task1Seen)
				}
			}, "-m", "debug")
		}()

		// The task must arrive while the handler is still blocked on release.
		select {
		case <-task1Seen:
		case <-time.After(5 * time.Second):
			Fail("streamed task did not arrive before run completed")
		}
		close(release)
		<-done

		Expect(err).ToNot(HaveOccurred())
		wantArgs := protocol.RunArgs{
			Project:    "home",
			Scope:      "home/ping",
			WorkingDir: "/work",
			Args:       []string{"-m", "debug"},
			Env:        map[string]string{"FOO": "bar"},
		}
		Expect(got).To(Equal(wantArgs))
		Expect(startedTasks).To(Equal([]string{"Write marker"}))
		Expect(streamed).To(HaveLen(1))
		Expect(streamed[0].Task).To(Equal("Write marker"))
		Expect(streamed[0].Host).To(Equal("web1"))
		Expect(streamed[0].Status).To(Equal("changed"))
		Expect(streamed[0].Diff).To(Equal("+new"))
		Expect(streamed[0].FinishedAt).To(BeTemporally("==", t1))
		Expect(result.ExitCode).To(Equal(7))
		Expect(result.DisplayTail).To(Equal("ERROR! the playbook could not be found"))
		Expect(string(result.Facts["host"])).To(Equal(`{"ok":true}`))
		Expect(result.Hosts).To(HaveLen(1))
		Expect(result.Hosts[0].Host).To(Equal("web1"))
		Expect(result.Hosts[0].Changed).To(Equal(1))
		Expect(result.Tasks).To(HaveLen(1))
		Expect(result.Tasks[0].Status).To(Equal("changed"))
		Expect(result.Tasks[0].Diff).To(Equal("+new"))
	})

	It("propagates a handler error to the client", func() {
		cli := startServer(GinkgoT(), testHandler{run: func(protocol.RunArgs, func(protocol.StreamEvent)) protocol.RunReply {
			return protocol.RunReply{Result: protocol.Result{ExitCode: 3, DisplayTail: "ERROR! setup failed"}, Error: "setup failed"}
		}})

		result, err := cli.RunPlaybook(context.Background(), "", "", ".", nil, false, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(Equal("setup failed"))
		Expect(result.ExitCode).To(Equal(3))
		Expect(result.DisplayTail).To(Equal("ERROR! setup failed"))
	})

	It("cancels an in-flight run and keeps the connection usable", func() {
		started := make(chan struct{})
		release := make(chan struct{})
		cli := startServer(GinkgoT(), testHandler{run: func(protocol.RunArgs, func(protocol.StreamEvent)) protocol.RunReply {
			close(started)
			<-release
			return protocol.RunReply{}
		}})

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := cli.RunPlaybook(ctx, "", "", ".", nil, false, nil)
			done <- err
		}()

		select {
		case <-started:
		case <-time.After(5 * time.Second):
			Fail("handler did not start")
		}
		cancel()
		select {
		case err := <-done:
			Expect(err).To(HaveOccurred())
		case <-time.After(5 * time.Second):
			Fail("RunPlaybook did not return after cancellation")
		}

		close(release)
		deadline := time.Now().Add(2 * time.Second)
		for {
			err := cli.Ping(context.Background())
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				Fail(fmt.Sprintf("Ping after cancellation: %v", err))
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	It("serves concurrent calls", func() {
		bothStarted := make(chan struct{})
		var mu sync.Mutex
		started := 0
		cli := startServer(GinkgoT(), testHandler{run: func(protocol.RunArgs, func(protocol.StreamEvent)) protocol.RunReply {
			mu.Lock()
			started++
			n := started
			mu.Unlock()
			if n == 2 {
				close(bothStarted)
			}
			<-bothStarted
			return protocol.RunReply{}
		}})

		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				_, err := cli.RunPlaybook(context.Background(), "", "", ".", nil, false, nil)
				errs <- err
			}()
		}
		for i := 0; i < 2; i++ {
			Expect(<-errs).ToNot(HaveOccurred())
		}
	})
})
