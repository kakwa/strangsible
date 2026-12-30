package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cfg "github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/playbook"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

type sseFrame struct {
	ID    string
	Event string
	Data  string
}

func readSSEFrames(r *bufio.Reader) ([]sseFrame, error) {
	var (
		frames []sseFrame
		cur    sseFrame
		hasAny bool
	)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if hasAny {
					frames = append(frames, cur)
					cur = sseFrame{}
					hasAny = false
				}
			case strings.HasPrefix(line, ":"):
				// SSE comment / keepalive
			case strings.HasPrefix(line, "id:"):
				cur.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
				hasAny = true
			case strings.HasPrefix(line, "event:"):
				cur.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				hasAny = true
			case strings.HasPrefix(line, "data:"):
				val := strings.TrimPrefix(line, "data:")
				val = strings.TrimPrefix(val, " ")
				if cur.Data != "" {
					cur.Data += "\n"
				}
				cur.Data += val
				hasAny = true
			}
		}
		if err != nil {
			if hasAny {
				frames = append(frames, cur)
			}
			return frames, err
		}
	}
}

func readNextSSEFrame(r *bufio.Reader) (sseFrame, error) {
	var (
		cur    sseFrame
		hasAny bool
	)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if hasAny {
					return cur, nil
				}
			case strings.HasPrefix(line, ":"):
			case strings.HasPrefix(line, "id:"):
				cur.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
				hasAny = true
			case strings.HasPrefix(line, "event:"):
				cur.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				hasAny = true
			case strings.HasPrefix(line, "data:"):
				val := strings.TrimPrefix(line, "data:")
				val = strings.TrimPrefix(val, " ")
				if cur.Data != "" {
					cur.Data += "\n"
				}
				cur.Data += val
				hasAny = true
			}
		}
		if err != nil {
			return cur, err
		}
	}
}

func newSQLiteSSEServer(t GinkgoTInterface) (*Server, *store.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sse.db")
	st, err := store.Open(context.Background(), dbPath)
	Expect(err).ToNot(HaveOccurred())
	t.Cleanup(func() { _ = st.Close() })

	projects := []cfg.ProjectConfig{{
		Name: "home",
		Playbooks: []cfg.PlaybookConfig{
			{Name: "site", Playbook: "site.yml", Inventory: "inventory.ini"},
		},
	}}
	Expect(st.SyncProjects(context.Background(), projects)).To(Succeed())

	apr := playbook.New(projects, openAPIExecutor{}, st, zap.NewNop())
	srv := New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st}, nil, zap.NewNop())
	return srv, st, dbPath
}

var _ = Describe("wantsSSE", func() {
	for _, tc := range []struct {
		name    string
		url     string
		accept  string
		want    bool
		wantErr bool
	}{
		{name: "default json", url: "/runs/1", want: false},
		{name: "sse=true", url: "/runs/1?sse=true", want: true},
		{name: "bare sse", url: "/runs/1?sse", want: true},
		{name: "sse=1", url: "/runs/1?sse=1", want: true},
		{name: "sse=false overrides accept", url: "/runs/1?sse=false", accept: "text/event-stream", want: false},
		{name: "invalid sse", url: "/runs/1?sse=maybe", wantErr: true},
		{name: "accept text/event-stream", url: "/runs/1", accept: "text/event-stream", want: true},
		{name: "accept list with text/event-stream", url: "/runs/1", accept: "application/json, text/event-stream;q=0.9", want: true},
		{name: "accept zero quality ignored", url: "/runs/1", accept: "text/event-stream;q=0", want: false},
	} {
		It(tc.name, func() {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			got, err := wantsSSE(req)
			if tc.wantErr {
				Expect(err).To(HaveOccurred())
				return
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal(tc.want))
		})
	}
})

var _ = Describe("Run SSE streaming", func() {
	It("streams run state transitions and tasks live as they are recorded", func() {
		srv, st, _ := newSQLiteSSEServer(GinkgoT())
		ctx := context.Background()

		run := store.RunRecord{
			Project:  "home",
			Playbook: "site",
			State:    store.RunStateQueued,
		}
		Expect(st.CreateRun(ctx, &run)).To(Succeed())

		ts := httptest.NewServer(srv.Routes())
		defer ts.Close()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			ts.URL+"/api/v1/projects/home/playbooks/site/runs/"+run.ID.String()+"?sse=true", nil)
		Expect(err).ToNot(HaveOccurred())
		resp, err := ts.Client().Do(req)
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = resp.Body.Close() }()

		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(resp.Header.Get("Content-Type")).To(Equal("text/event-stream"))
		Expect(resp.Header.Get("Cache-Control")).To(Equal("no-cache"))

		reader := bufio.NewReader(resp.Body)

		// Frame 1: initial queued state.
		f, err := readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))
		var meta runMeta
		Expect(json.Unmarshal([]byte(f.Data), &meta)).To(Succeed())
		Expect(meta.State).To(Equal(store.RunStateQueued))

		// Transition to running.
		run.State = store.RunStateRunning
		Expect(st.UpdateRun(ctx, run)).To(Succeed())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))
		Expect(json.Unmarshal([]byte(f.Data), &meta)).To(Succeed())
		Expect(meta.State).To(Equal(store.RunStateRunning))

		// Announce the currently executing task before it finishes.
		Expect(st.UpdateRunCurrentTask(ctx, run.ID, "Install nginx")).To(Succeed())
		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))
		Expect(json.Unmarshal([]byte(f.Data), &meta)).To(Succeed())
		Expect(meta.CurrentTask).To(Equal("Install nginx"))

		// Record tasks one by one and expect them to stream immediately.
		t1, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Install nginx", Status: "changed", Diff: "+nginx",
		})
		Expect(err).ToNot(HaveOccurred())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("task"))
		Expect(f.ID).To(Equal(strconv.FormatUint(t1.ID, 10)))
		var gotTask store.TaskRunRecord
		Expect(json.Unmarshal([]byte(f.Data), &gotTask)).To(Succeed())
		Expect(gotTask.Task).To(Equal("Install nginx"))
		Expect(gotTask.Host).To(Equal("web1"))
		Expect(gotTask.Diff).To(Equal("+nginx"))

		t2, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web2", Task: "Start nginx", Status: "ok",
		})
		Expect(err).ToNot(HaveOccurred())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("task"))
		Expect(f.ID).To(Equal(strconv.FormatUint(t2.ID, 10)))
		Expect(json.Unmarshal([]byte(f.Data), &gotTask)).To(Succeed())
		Expect(gotTask.Task).To(Equal("Start nginx"))

		// Finalize the run: expect updated run event + terminal done event.
		Expect(st.SaveRun(ctx, store.RunInput{
			Run: store.RunRecord{
				ID: run.ID, Project: "home", Playbook: "site",
				StartedAt: run.StartedAt, FinishedAt: time.Now().UTC(),
				DurationMS: 2500, ExitCode: 0, Success: true,
				Hosts: 2, ChangedHosts: 1, State: store.RunStateCompleted,
			},
			Hosts: []store.HostRunRecord{
				{Host: "web1", Status: "changed", TaskCounters: store.TaskCounters{Changed: 1}},
				{Host: "web2", Status: "ok", TaskCounters: store.TaskCounters{Ok: 1}},
			},
			TasksRecorded: true,
		})).To(Succeed())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))
		meta = runMeta{}
		Expect(json.Unmarshal([]byte(f.Data), &meta)).To(Succeed())
		Expect(meta.State).To(Equal(store.RunStateCompleted))
		Expect(meta.CurrentTask).To(BeEmpty())
		Expect(meta.Success).To(BeTrue())
		Expect(meta.Hosts).To(Equal(2))

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("done"))
		Expect(json.Unmarshal([]byte(f.Data), &meta)).To(Succeed())
		Expect(meta.State).To(Equal(store.RunStateCompleted))
	})

	It("supports Accept: text/event-stream, after/Last-Event-ID resuming, host filtering, and /tasks SSE", func() {
		srv, st, _ := newSQLiteSSEServer(GinkgoT())
		ctx := context.Background()

		run := store.RunRecord{Project: "home", Playbook: "site", State: store.RunStateRunning}
		Expect(st.CreateRun(ctx, &run)).To(Succeed())
		t1, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Task 1", Status: "ok",
		})
		Expect(err).ToNot(HaveOccurred())
		t2, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web2", Task: "Task 2", Status: "changed",
		})
		Expect(err).ToNot(HaveOccurred())
		t3, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Task 3", Status: "ok",
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(st.SaveRun(ctx, store.RunInput{
			Run: store.RunRecord{
				ID: run.ID, Project: "home", Playbook: "site",
				FinishedAt: time.Now().UTC(), Success: true, Hosts: 2, State: store.RunStateCompleted,
			},
			Hosts: []store.HostRunRecord{
				{Host: "web1", Status: "ok", TaskCounters: store.TaskCounters{Ok: 2}},
				{Host: "web2", Status: "changed", TaskCounters: store.TaskCounters{Changed: 1}},
			},
			TasksRecorded: true,
		})).To(Succeed())

		// 1. /tasks with Accept: text/event-stream and Last-Event-ID=t1.ID resumes at t2, t3 (no "run" event).
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/projects/home/playbooks/site/runs/"+run.ID.String()+"/tasks", nil)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Last-Event-ID", strconv.FormatUint(t1.ID, 10))
		rec := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Header().Get("Content-Type")).To(Equal("text/event-stream"))

		frames, _ := readSSEFrames(bufio.NewReader(rec.Body))
		Expect(frames).To(HaveLen(3)) // t2, t3, done
		Expect(frames[0].Event).To(Equal("task"))
		Expect(frames[0].ID).To(Equal(strconv.FormatUint(t2.ID, 10)))
		Expect(frames[1].Event).To(Equal("task"))
		Expect(frames[1].ID).To(Equal(strconv.FormatUint(t3.ID, 10)))
		Expect(frames[2].Event).To(Equal("done"))

		// 2. Host-scoped run SSE filters tasks to web1 and honors ?after=t1.ID.
		req = httptest.NewRequest(http.MethodGet,
			"/api/v1/projects/home/playbooks/site/hosts/web1/runs/"+run.ID.String()+"?sse=true&after="+strconv.FormatUint(t1.ID, 10), nil)
		rec = httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusOK))

		frames, _ = readSSEFrames(bufio.NewReader(rec.Body))
		Expect(frames).To(HaveLen(3)) // run, t3 (t2 is web2, t1 <= after), done
		Expect(frames[0].Event).To(Equal("run"))
		Expect(frames[1].Event).To(Equal("task"))
		Expect(frames[1].ID).To(Equal(strconv.FormatUint(t3.ID, 10)))
		Expect(frames[2].Event).To(Equal("done"))

		// 3. Invalid sse or after parameters return 400 problem JSON before streaming.
		for _, bad := range []string{
			"/api/v1/projects/home/playbooks/site/runs/" + run.ID.String() + "?sse=notabool",
			"/api/v1/projects/home/playbooks/site/runs/" + run.ID.String() + "?sse=true&after=abc",
		} {
			rec = httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, bad, nil))
			Expect(rec.Code).To(Equal(http.StatusBadRequest), "url %s", bad)
		}
	})

	It("picks up tasks written by another node via polling fallback (HA mode)", func() {
		oldPoll := ssePollInterval
		ssePollInterval = 25 * time.Millisecond
		defer func() { ssePollInterval = oldPoll }()

		srv, st, dbPath := newSQLiteSSEServer(GinkgoT())
		ctx := context.Background()

		// Open a second independent store handle pointing at the same DB file
		// to simulate another app node in an HA cluster.
		otherNode, err := store.Open(ctx, dbPath)
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = otherNode.Close() }()

		run := store.RunRecord{Project: "home", Playbook: "site", State: store.RunStateRunning}
		Expect(st.CreateRun(ctx, &run)).To(Succeed())

		ts := httptest.NewServer(srv.Routes())
		defer ts.Close()

		resp, err := ts.Client().Get(ts.URL + "/api/v1/projects/home/runs/" + run.ID.String() + "?sse=true")
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = resp.Body.Close() }()

		reader := bufio.NewReader(resp.Body)
		f, err := readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))

		// Write task and completion through otherNode (does NOT fire srv's local pubsub).
		_, err = otherNode.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Remote node task", Status: "ok",
		})
		Expect(err).ToNot(HaveOccurred())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("task"))
		Expect(f.Data).To(ContainSubstring("Remote node task"))

		Expect(otherNode.SaveRun(ctx, store.RunInput{
			Run: store.RunRecord{
				ID: run.ID, Project: "home", Playbook: "site",
				FinishedAt: time.Now().UTC(), Success: true, Hosts: 1, State: store.RunStateCompleted,
			},
			Hosts:         []store.HostRunRecord{{Host: "web1", Status: "ok", TaskCounters: store.TaskCounters{Ok: 1}}},
			TasksRecorded: true,
		})).To(Succeed())

		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))
		f, err = readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("done"))
	})

	It("allows host-scoped access mid-run once the host has a recorded task", func() {
		srv, st, _ := newSQLiteSSEServer(GinkgoT())
		ctx := context.Background()

		// Playbook-wide run (no Limit) still running, no HostRun recap yet.
		run := store.RunRecord{Project: "home", Playbook: "site", State: store.RunStateRunning}
		Expect(st.CreateRun(ctx, &run)).To(Succeed())
		_, err := st.RecordTaskRun(ctx, run.ID, "home", "site", store.TaskRunRecord{
			Host: "web1", Task: "Gather facts", Status: "ok",
		})
		Expect(err).ToNot(HaveOccurred())

		// web1 is reachable right away; web2 is not yet in this run.
		rec := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
			"/api/v1/projects/home/playbooks/site/hosts/web1/runs/"+run.ID.String(), nil))
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Body.String()).To(ContainSubstring("Gather facts"))

		rec = httptest.NewRecorder()
		srv.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
			"/api/v1/projects/home/playbooks/site/hosts/web2/runs/"+run.ID.String(), nil))
		Expect(rec.Code).To(Equal(http.StatusNotFound))
	})

	It("closes active SSE streams promptly on server shutdown", func() {
		srv, st, _ := newSQLiteSSEServer(GinkgoT())
		ctx := context.Background()

		run := store.RunRecord{Project: "home", Playbook: "site", State: store.RunStateRunning}
		Expect(st.CreateRun(ctx, &run)).To(Succeed())

		ts := httptest.NewServer(srv.Routes())
		defer ts.Close()

		resp, err := ts.Client().Get(ts.URL + "/api/v1/projects/home/playbooks/site/runs/" + run.ID.String() + "?sse=true")
		Expect(err).ToNot(HaveOccurred())
		defer func() { _ = resp.Body.Close() }()

		reader := bufio.NewReader(resp.Body)
		f, err := readNextSSEFrame(reader)
		Expect(err).ToNot(HaveOccurred())
		Expect(f.Event).To(Equal("run"))

		// Trigger shutdown stream close; reading the next frame must return EOF immediately.
		srv.closeStreams()
		done := make(chan error, 1)
		go func() {
			_, rerr := readNextSSEFrame(reader)
			done <- rerr
		}()
		Eventually(done, 2*time.Second).Should(Receive(HaveOccurred()))
	})
})

var _ = Describe("sseAfterID", func() {
	It("takes the maximum of after query param and Last-Event-ID header", func() {
		req := httptest.NewRequest(http.MethodGet, "/runs/1?sse=true&after=10", nil)
		req.Header.Set("Last-Event-ID", "25")
		got, err := sseAfterID(req)
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal(uint64(25)))

		req = httptest.NewRequest(http.MethodGet, "/runs/1?sse=true&after=40", nil)
		req.Header.Set("Last-Event-ID", "25")
		got, err = sseAfterID(req)
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal(uint64(40)))
	})
})
