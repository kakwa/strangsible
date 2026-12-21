package e2e_test

import (
	"context"
	"net/http"

	"github.com/kakwa/strangsible/controller/jobqueue"
	store "github.com/kakwa/strangsible/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Run Triggers", func() {
	const siteRuns = "/api/v1/projects/home/playbooks/site/runs"

	It("queues a run and exposes it through the run history", func() {
		s := newE2EStack(GinkgoT(), "e2e-runs")
		ctx := context.Background()
		auth := sessionAuth(s.login(GinkgoT(), "runner", "runner-pw"))

		resp := s.post(GinkgoT(), siteRuns,
			`{"comment":"deploy hotfix","check":true,"limit":"web1"}`, auth)
		Expect(resp.Status).To(Equal(http.StatusAccepted), "body %s", resp.Body)
		trig := decodeJSON[struct {
			Status   string `json:"status"`
			RunID    uint64 `json:"run_id"`
			Project  string `json:"project"`
			Playbook string `json:"playbook"`
			Check    bool   `json:"check"`
			Comment  string `json:"comment"`
			Limit    string `json:"limit"`
		}](GinkgoT(), resp.Body)
		Expect(trig.Status).To(Equal(store.RunStateQueued))
		Expect(trig.RunID).ToNot(BeZero())
		Expect(trig.Project).To(Equal("home"))
		Expect(trig.Playbook).To(Equal("site"))
		Expect(trig.Check).To(BeTrue())
		Expect(trig.Comment).To(Equal("deploy hotfix"))
		Expect(trig.Limit).To(Equal("web1"))

		// The queue was handed the run.
		Expect(s.Enqueue.calls).To(HaveLen(1))
		Expect(s.Enqueue.calls[0]).To(Equal(enqueueCall{project: "home", playbook: "site", runID: trig.RunID, check: true}))

		// The run record landed in the store.
		record, err := s.Store.Run(ctx, trig.RunID)
		Expect(err).ToNot(HaveOccurred())
		Expect(record.State).To(Equal(store.RunStateQueued))
		Expect(record.JobID).To(Equal("job-1"))
		Expect(record.Comment).To(Equal("deploy hotfix"))
		Expect(record.Limit).To(Equal("web1"))
		Expect(record.Check).To(BeTrue())

		// The playbook-scoped history lists it.
		resp = s.get(GinkgoT(), siteRuns, auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		history := decodeJSON[struct {
			Data []struct {
				ID       uint64 `json:"id"`
				Playbook string `json:"playbook"`
				State    string `json:"state"`
				Comment  string `json:"comment"`
			} `json:"data"`
		}](GinkgoT(), resp.Body)
		Expect(history.Data).To(HaveLen(1))
		Expect(history.Data[0].ID).To(Equal(trig.RunID))
		Expect(history.Data[0].Playbook).To(Equal("site"))
		Expect(history.Data[0].State).To(Equal(store.RunStateQueued))
	})

	It("answers a second run of an in-flight pair with a conflict", func() {
		s := newE2EStack(GinkgoT(), "e2e-runs-inflight")
		auth := sessionAuth(s.login(GinkgoT(), "runner", "runner-pw"))

		Expect(s.post(GinkgoT(), siteRuns, "", auth).Status).To(Equal(http.StatusAccepted))

		// The queue reports the pair already in flight.
		s.Enqueue.err = jobqueue.ErrRunInFlight
		resp := s.post(GinkgoT(), siteRuns, "", auth)
		Expect(resp.Status).To(Equal(http.StatusConflict), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("conflict"))

		// A different pair is unaffected.
		s.Enqueue.err = nil
		Expect(s.post(GinkgoT(), "/api/v1/projects/home/playbooks/other/runs", "", auth).Status).
			To(Equal(http.StatusAccepted))
	})

	It("gates the trigger by role and answers unknown targets", func() {
		s := newE2EStack(GinkgoT(), "e2e-runs-gates")

		Expect(s.post(GinkgoT(), siteRuns, "", nil).Status).To(Equal(http.StatusUnauthorized))

		viewer := sessionAuth(s.login(GinkgoT(), "viewer", "viewer-pw"))
		resp := s.post(GinkgoT(), siteRuns, "", viewer)
		Expect(resp.Status).To(Equal(http.StatusForbidden), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("insufficient-role"))

		auth := sessionAuth(s.login(GinkgoT(), "runner", "runner-pw"))
		resp = s.post(GinkgoT(), "/api/v1/projects/home/playbooks/nope/runs", "", auth)
		Expect(resp.Status).To(Equal(http.StatusNotFound), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("unknown-playbook"))

		resp = s.post(GinkgoT(), "/api/v1/projects/nope/playbooks/site/runs", "", auth)
		Expect(resp.Status).To(Equal(http.StatusNotFound), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("unknown-project"))
	})
})
