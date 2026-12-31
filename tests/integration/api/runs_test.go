package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kakwa/strangsible/api"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/controller/queue"
	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

var _ = Describe("Project Run Detail", func() {
	It("exposes per-task results and scopes runs to the project", func() {
		st := testutil.OpenDB(GinkgoT(), "api-runs")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		ctx := context.Background()
		syncTestProjects(GinkgoT(), st)
		Expect(st.SaveRun(ctx, store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "site", Success: false, Hosts: 2, FailedHosts: 1,
				ErrorMessage: "ansible-playbook exited with code 4; last output:\nERROR! the playbook could not be found",
			},
			Hosts: []store.HostRunRecord{
				{Host: "web1", Status: "changed", Changed: 1},
				{Host: "db1", Status: "failed", Failed: 1},
			},
			Tasks: []store.TaskStateRecord{
				{Host: "web1", Task: "Install nginx", Status: "changed", LastDiff: "+nginx"},
				{Host: "db1", Task: "Install nginx", Status: "failed", LastError: "boom"},
			},
		})).To(Succeed())
		// A run of another project, to prove the detail endpoint scopes runs.
		edgeRunID := uuid.New()
		Expect(st.SaveRun(ctx, store.RunInput{Run: store.RunRecord{
			ID: edgeRunID, Project: "edge", Playbook: "site",
		}})).To(Succeed())
		s := newProjectServer(st)

		list := doGet(GinkgoT(), s, "/api/v1/projects/home/runs")
		Expect(list.Code).To(Equal(http.StatusOK), "body %s", list.Body.String())
		runs, _ := decodeList[struct {
			ID          uuid.UUID `json:"id"`
			FailedHosts int       `json:"failed_hosts"`
		}](GinkgoT(), list.Body.Bytes())
		Expect(runs).To(HaveLen(1), "want one run with its host counts")
		Expect(runs[0].FailedHosts).To(Equal(1))

		detail := doGet(GinkgoT(), s, "/api/v1/projects/home/runs/"+runs[0].ID.String())
		Expect(detail.Code).To(Equal(http.StatusOK), "body %s", detail.Body.String())
		var run struct {
			ID      uuid.UUID `json:"id"`
			Success bool      `json:"success"`
			Error   string    `json:"error"`
			Tasks   []struct {
				Host   string `json:"host"`
				Task   string `json:"task"`
				Status string `json:"status"`
				Diff   string `json:"diff"`
				Error  string `json:"error"`
			} `json:"tasks"`
		}
		Expect(json.Unmarshal(detail.Body.Bytes(), &run)).To(Succeed())
		Expect(run.ID).To(Equal(runs[0].ID))
		Expect(run.Success).To(BeFalse())
		Expect(run.Error).To(ContainSubstring("ERROR! the playbook could not be found"))
		Expect(run.Tasks).To(HaveLen(2), "want the two per-task results")
		Expect(run.Tasks[0].Host).To(Equal("web1"))
		Expect(run.Tasks[0].Status).To(Equal("changed"))
		Expect(run.Tasks[0].Diff).ToNot(BeEmpty())
		Expect(run.Tasks[1].Host).To(Equal("db1"))
		Expect(run.Tasks[1].Status).To(Equal("failed"))
		Expect(run.Tasks[1].Error).ToNot(BeEmpty())

		// A run of another project is not reachable through this one.
		Expect(doGet(GinkgoT(), s, "/api/v1/projects/home/runs/"+edgeRunID.String()).Code).
			To(Equal(http.StatusNotFound))
	})
})

type enqueueCall struct {
	project  string
	playbook string
	runID    uuid.UUID
	check    bool
}

type recordingEnqueuer struct {
	calls    []enqueueCall
	canceled []string
	err      error
}

func (e *recordingEnqueuer) EnqueueRun(_ context.Context, project, playbook string, runID uuid.UUID, check bool) (string, error) {
	e.calls = append(e.calls, enqueueCall{project, playbook, runID, check})
	if e.err != nil {
		return "", e.err
	}
	return "job-1", nil
}

func (e *recordingEnqueuer) CancelRun(_ context.Context, jobID string) error {
	e.canceled = append(e.canceled, jobID)
	return e.err
}

func newRunTestServer(t GinkgoTInterface, st *store.DB, enq queue.RunEnqueuer) *api.Server {
	t.Helper()
	syncTestProjects(t, st)
	apr := playbook.New(testProjects, stubExecutor{}, st, zap.NewNop())
	return api.New(&cfg.ServerConfig{AuthDisable: true}, &controller.Controller{Applier: apr, Store: st, Enqueuer: enq}, nil, zap.NewNop())
}

const siteRunsPath = "/api/v1/projects/home/playbooks/site/runs"

var _ = Describe("Playbook Run Trigger", func() {
	It("queues a commented run and exposes it through the playbook-scoped endpoints", func() {
		st := testutil.OpenDB(GinkgoT(), "api-trigger-run")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		enq := &recordingEnqueuer{}
		s := newRunTestServer(GinkgoT(), st, enq)

		// An older run of the same playbook, so the list below has a next page.
		Expect(st.SaveRun(context.Background(), store.RunInput{Run: store.RunRecord{
			Project: "home", Playbook: "site",
		}})).To(Succeed())

		rec := postJSON(GinkgoT(), s, siteRunsPath,
			`{"comment":"deploy hotfix","check":true,"limit":"web1"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusAccepted), "body %s", rec.Body.String())
		var out struct {
			Status   string    `json:"status"`
			RunID    uuid.UUID `json:"run_id"`
			Project  string    `json:"project"`
			Playbook string    `json:"playbook"`
			Check    bool      `json:"check"`
			Limit    string    `json:"limit"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &out)).To(Succeed())
		Expect(out.Status).To(Equal(store.RunStateQueued))
		Expect(out.RunID).ToNot(Equal(uuid.Nil))
		Expect(out.Project).To(Equal("home"))
		Expect(out.Playbook).To(Equal("site"))
		Expect(out.Check).To(BeTrue())
		Expect(out.Limit).To(Equal("web1"))
		Expect(enq.calls).To(HaveLen(1), "want one home/site call for run %s with check", out.RunID)
		Expect(enq.calls[0].runID).To(Equal(out.RunID))
		Expect(enq.calls[0].project).To(Equal("home"))
		Expect(enq.calls[0].playbook).To(Equal("site"))
		Expect(enq.calls[0].check).To(BeTrue())

		record, err := st.Run(context.Background(), out.RunID)
		Expect(err).ToNot(HaveOccurred())
		Expect(record.Limit).To(Equal("web1"))
		Expect(record.JobID).To(Equal("job-1"))
		Expect(record.State).To(Equal(store.RunStateQueued))
		Expect(record.Check).To(BeTrue())

		// The new playbook-scoped list is an envelope and carries the trigger
		// metadata; a run of another playbook is filtered out.
		Expect(st.SaveRun(context.Background(), store.RunInput{Run: store.RunRecord{
			Project: "home", Playbook: "other",
		}})).To(Succeed())
		list := doGet(GinkgoT(), s, siteRunsPath+"?limit=1")
		Expect(list.Code).To(Equal(http.StatusOK), "body %s", list.Body.String())
		runs, links := decodeList[struct {
			ID    uuid.UUID `json:"id"`
			Limit string    `json:"limit"`
		}](GinkgoT(), list.Body.Bytes())
		Expect(runs).To(HaveLen(1), "want just the triggered run")
		Expect(runs[0].ID).To(Equal(out.RunID))
		Expect(runs[0].Limit).To(Equal("web1"))
		Expect(links.Limit).To(Equal(1))
		Expect(links.HasMore).To(BeTrue())
		Expect(links.Next).ToNot(BeEmpty())

		detailPath := siteRunsPath + "/" + out.RunID.String()
		detail := doGet(GinkgoT(), s, detailPath)
		Expect(detail.Code).To(Equal(http.StatusOK), "body %s", detail.Body.String())
		var detailRun struct {
			Limit string                `json:"limit"`
			Tasks []store.TaskRunRecord `json:"tasks"`
		}
		Expect(json.Unmarshal(detail.Body.Bytes(), &detailRun)).To(Succeed())
		Expect(detailRun.Limit).To(Equal("web1"))
		Expect(detailRun.Tasks).To(BeEmpty(), "want an empty task list for a queued run")
		// A malformed run ID is a bad request; a well-formed but unknown one
		// is not found.
		Expect(doGet(GinkgoT(), s, siteRunsPath+"/999999").Code).To(Equal(http.StatusBadRequest))
		Expect(doGet(GinkgoT(), s,
			siteRunsPath+"/"+uuid.NewString()).Code).To(Equal(http.StatusNotFound))
		Expect(doGet(GinkgoT(), s,
			"/api/v1/projects/home/playbooks/other/runs/"+out.RunID.String()).Code).
			To(Equal(http.StatusNotFound))
	})

	It("answers 409 and drops the reserved run record when the pair is in flight", func() {
		st := testutil.OpenDB(GinkgoT(), "api-trigger-inflight")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		enq := &recordingEnqueuer{err: queue.ErrRunInFlight}
		s := newRunTestServer(GinkgoT(), st, enq)

		rec := postJSON(GinkgoT(), s, siteRunsPath, `{"comment":"duplicate"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusConflict), "body %s", rec.Body.String())
		Expect(enq.calls).To(HaveLen(1))

		// The record reserved for the rejected job must be dropped: retention
		// pruning keeps queued runs forever, so it would linger otherwise.
		runs, err := st.ListRuns(context.Background(), 10)
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(BeEmpty(), "the orphaned run record should be deleted")
	})
})

var _ = Describe("Host Run Trigger", func() {
	It("uses the URL host as the run limit", func() {
		st := testutil.OpenDB(GinkgoT(), "api-trigger-host-run")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		enq := &recordingEnqueuer{}
		s := newRunTestServer(GinkgoT(), st, enq)
		path := "/api/v1/projects/home/playbooks/site/hosts/web1/runs"

		rec := postJSON(GinkgoT(), s, path, `{"comment":"one host","limit":"ignored"}`, nil)
		Expect(rec.Code).To(Equal(http.StatusAccepted), "body %s", rec.Body.String())
		var out struct {
			RunID uuid.UUID `json:"run_id"`
			Limit string    `json:"limit"`
		}
		Expect(json.Unmarshal(rec.Body.Bytes(), &out)).To(Succeed())
		Expect(out.Limit).To(Equal("web1"))

		// A queued host run is readable immediately, before any recap exists.
		id := out.RunID.String()
		queued := doGet(GinkgoT(), s, path+"/"+id)
		Expect(queued.Code).To(Equal(http.StatusOK), "body %s", queued.Body.String())
		var queuedRun struct {
			State string `json:"state"`
			Limit string `json:"limit"`
			Tasks []any  `json:"tasks"`
		}
		Expect(json.Unmarshal(queued.Body.Bytes(), &queuedRun)).To(Succeed())
		Expect(queuedRun.State).To(Equal(store.RunStateQueued))
		Expect(queuedRun.Limit).To(Equal("web1"))
		Expect(queuedRun.Tasks).To(BeEmpty())
		hostList := doGet(GinkgoT(), s, path+"?limit=10")
		Expect(hostList.Code).To(Equal(http.StatusOK), "body %s", hostList.Body.String())
		listed, _ := decodeList[struct {
			RunID  uuid.UUID `json:"run_id"`
			Status string    `json:"status"`
		}](GinkgoT(), hostList.Body.Bytes())
		Expect(listed).To(HaveLen(1), "want the queued web1 run")
		Expect(listed[0].RunID).To(Equal(out.RunID))
		Expect(listed[0].Status).To(Equal(store.RunStateQueued))

		// Finalize the record with a host recap so the host-scoped detail can
		// verify that this run really happened on web1.
		Expect(st.SaveRun(context.Background(), store.RunInput{
			Run: store.RunRecord{
				ID: out.RunID, Project: "home", Playbook: "site",
				Success: true, Hosts: 1,
			},
			Hosts: []store.HostRunRecord{{Host: "web1", Status: "ok", Ok: 1}},
		})).To(Succeed())
		record, err := st.Run(context.Background(), out.RunID)
		Expect(err).ToNot(HaveOccurred())
		Expect(record.Limit).To(Equal("web1"))

		detail := doGet(GinkgoT(), s, path+"/"+id)
		Expect(detail.Code).To(Equal(http.StatusOK), "body %s", detail.Body.String())
		var detailRun struct {
			ID    uuid.UUID `json:"id"`
			Limit string    `json:"limit"`
			Tasks []struct {
				Host   string `json:"host"`
				Status string `json:"status"`
			} `json:"tasks"`
		}
		Expect(json.Unmarshal(detail.Body.Bytes(), &detailRun)).To(Succeed())
		Expect(detailRun.ID).To(Equal(out.RunID))
		Expect(detailRun.Limit).To(Equal("web1"))
		Expect(detailRun.Tasks).To(BeEmpty())
		Expect(doGet(GinkgoT(), s,
			"/api/v1/projects/home/playbooks/site/hosts/web2/runs/"+id).Code).To(Equal(http.StatusNotFound))
	})
})

var _ = Describe("Run Task Listing", func() {
	It("lists per-host tasks through the envelope and scopes them to the URL host", func() {
		st := testutil.OpenDB(GinkgoT(), "api-run-tasks")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		ctx := context.Background()
		var record store.RunRecord
		record.Project = "home"
		record.Playbook = "site"
		syncTestProjects(GinkgoT(), st)
		Expect(st.CreateRun(ctx, &record)).To(Succeed())
		// The worker finalizes the run once its results are in; a terminal
		// state is also what lets the SSE streams below close with "done"
		// instead of polling forever.
		record.State = store.RunStateCompleted
		record.FinishedAt = time.Now().UTC()
		record.Success = true
		// The run touches two hosts. A host-scoped tasks URL must return only
		// that host's results; the playbook-scoped URL still returns all of
		// them.
		Expect(st.SaveRun(ctx, store.RunInput{
			Run: record,
			Hosts: []store.HostRunRecord{
				{Host: "web1", Status: "changed", TaskCounters: store.TaskCounters{Changed: 1}},
				{Host: "web2", Status: "ok", TaskCounters: store.TaskCounters{Ok: 1}},
			},
			Tasks: []store.TaskStateRecord{
				{Project: "home", Host: "web1", Task: "Install nginx", Status: "changed",
					LastDiff: "--- before\n+++ after", LastRunAt: record.StartedAt},
				{Project: "home", Host: "web2", Task: "Install nginx", Status: "ok",
					LastRunAt: record.StartedAt},
			},
		})).To(Succeed())
		s := newRunTestServer(GinkgoT(), st, &recordingEnqueuer{})
		id := record.ID.String()

		type taskRow struct {
			ID     uint64 `json:"id"`
			Host   string `json:"host"`
			Task   string `json:"task"`
			Status string `json:"status"`
			Diff   string `json:"diff"`
		}
		getTasks := func(path string) ([]taskRow, testLinks) {
			rec := doGet(GinkgoT(), s, path)
			Expect(rec.Code).To(Equal(http.StatusOK), "GET %s: body %s", path, rec.Body.String())
			list, links := decodeList[taskRow](GinkgoT(), rec.Body.Bytes())
			return list, links
		}

		hostPath := "/api/v1/projects/home/playbooks/site/hosts/web1/runs/" + id + "/tasks"
		tasks, links := getTasks(hostPath + "?limit=1")
		Expect(tasks).To(HaveLen(1), "want only the web1 nginx task with a diff")
		Expect(tasks[0].Host).To(Equal("web1"))
		Expect(tasks[0].Task).To(Equal("Install nginx"))
		Expect(tasks[0].Status).To(Equal("changed"))
		Expect(tasks[0].Diff).ToNot(BeEmpty())
		Expect(links.Limit).To(Equal(1))
		Expect(links.Self).ToNot(BeEmpty())

		allTasks, _ := getTasks(siteRunsPath + "/" + id + "/tasks")
		Expect(allTasks).To(HaveLen(2), "want both hosts' results")

		wrongHost := "/api/v1/projects/home/playbooks/site/hosts/web3/runs/" + id + "/tasks"
		Expect(doGet(GinkgoT(), s, wrongHost).Code).To(Equal(http.StatusNotFound))

		// SSE mode on /tasks emits task events followed by done.
		sseRec := doGet(GinkgoT(), s, siteRunsPath+"/"+id+"/tasks?sse=true")
		Expect(sseRec.Code).To(Equal(http.StatusOK))
		Expect(sseRec.Header().Get("Content-Type")).To(Equal("text/event-stream"))
		body := sseRec.Body.String()
		Expect(body).To(ContainSubstring("event: task\n"))
		Expect(body).To(ContainSubstring("Install nginx"))
		Expect(body).To(ContainSubstring("event: done\n"))

		// SSE mode on run detail via Accept header emits run, task, and done.
		detailSSE := getWith(GinkgoT(), s, siteRunsPath+"/"+id, map[string]string{"Accept": "text/event-stream"})
		Expect(detailSSE.Code).To(Equal(http.StatusOK))
		Expect(detailSSE.Header().Get("Content-Type")).To(Equal("text/event-stream"))
		reader := bufio.NewReader(strings.NewReader(detailSSE.Body.String()))
		var events []string
		for {
			line, rerr := reader.ReadString('\n')
			if strings.HasPrefix(line, "event: ") {
				events = append(events, strings.TrimSpace(strings.TrimPrefix(line, "event: ")))
			}
			if rerr != nil {
				break
			}
		}
		Expect(events).To(Equal([]string{"run", "task", "task", "done"}))
	})
})

var _ = Describe("Run Trigger Errors", func() {
	var st *store.DB

	BeforeEach(func() {
		st = testutil.OpenDB(GinkgoT(), "api-trigger-run-errors")
		GinkgoT().Cleanup(func() { _ = st.Close() })
	})

	It("rejects a malformed body before a run record is created", func() {
		bad := newRunTestServer(GinkgoT(), st, &recordingEnqueuer{})
		Expect(postJSON(GinkgoT(), bad, siteRunsPath, `{"comment":`, nil).Code).To(Equal(http.StatusBadRequest))
	})

	It("answers 404 for an unknown playbook", func() {
		bad := newRunTestServer(GinkgoT(), st, &recordingEnqueuer{})
		Expect(postJSON(GinkgoT(), bad, "/api/v1/projects/home/playbooks/ghost/runs", `{}`, nil).Code).
			To(Equal(http.StatusNotFound))
	})

	It("answers 503 when no enqueuer is wired", func() {
		none := newRunTestServer(GinkgoT(), st, nil)
		Expect(postJSON(GinkgoT(), none, siteRunsPath, `{}`, nil).Code).To(Equal(http.StatusServiceUnavailable))
	})

	It("returns the queue error on enqueue failure", func() {
		failing := newRunTestServer(GinkgoT(), st, &recordingEnqueuer{err: errors.New("river down")})
		Expect(postJSON(GinkgoT(), failing, siteRunsPath, `{}`, nil).Code).To(Equal(http.StatusInternalServerError))
	})
})

var _ = Describe("Run Cancel", func() {
	It("cancels a queued run, notifies the queue, and rejects cancelling a completed run", func() {
		st := testutil.OpenDB(GinkgoT(), "api-cancel-run")
		GinkgoT().Cleanup(func() { _ = st.Close() })
		enq := &recordingEnqueuer{}
		s := newRunTestServer(GinkgoT(), st, enq)

		var triggered struct {
			RunID uuid.UUID `json:"run_id"`
		}
		trigRec := postJSON(GinkgoT(), s, siteRunsPath, `{}`, nil)
		Expect(trigRec.Code).To(Equal(http.StatusAccepted))
		Expect(json.NewDecoder(trigRec.Body).Decode(&triggered)).To(Succeed())

		var canceled struct {
			State    string `json:"state"`
			Canceled bool   `json:"canceled"`
		}
		runPath := siteRunsPath + "/" + triggered.RunID.String()
		cancelPatch := `[{"op":"replace","path":"/state","value":"cancelled"}]`

		// Reject unsupported patch payloads.
		Expect(patchJSON(GinkgoT(), s, runPath, `[{"op":"replace","path":"/state","value":"completed"}]`, nil).Code).To(Equal(http.StatusBadRequest))
		Expect(patchJSON(GinkgoT(), s, runPath, `[{"op":"add","path":"/other","value":"x"}]`, nil).Code).To(Equal(http.StatusBadRequest))

		cancelRec := patchJSON(GinkgoT(), s, runPath, cancelPatch, nil)
		Expect(cancelRec.Code).To(Equal(http.StatusOK))
		Expect(json.NewDecoder(cancelRec.Body).Decode(&canceled)).To(Succeed())
		Expect(canceled.State).To(Equal(store.RunStateCancelled))
		Expect(canceled.Canceled).To(BeTrue())
		Expect(enq.canceled).To(Equal([]string{"job-1"}))

		// Cancelling an already-cancelled run returns 409 Conflict.
		Expect(patchJSON(GinkgoT(), s, runPath, cancelPatch, nil).Code).To(Equal(http.StatusConflict))
	})
})
