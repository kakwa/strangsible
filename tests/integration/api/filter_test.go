package api_test

import (
	"context"
	"net/http"
	"time"

	"github.com/kakwa/strangsible/api"
	store "github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The match query parameter filters before pagination, so a client can search
// the whole list with cursors and the filter survives into the page links.
var _ = Describe("List Match Filter", func() {
	var s *api.Server

	BeforeEach(func() {
		st := testutil.OpenDB(GinkgoT(), "list-match")
		base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		seedRunAt(GinkgoT(), st, "home", "site", "web-01", base)
		seedRunAt(GinkgoT(), st, "home", "site", "web-02", base.Add(time.Hour))
		seedRunAt(GinkgoT(), st, "home", "other", "db-01", base.Add(2*time.Hour))
		s = newProjectServer(st)
	})

	It("filters the host list before pagination and preserves the filter in the links", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/hosts?limit=1&match=WEB")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		hosts, links := decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		Expect(hosts).To(HaveLen(1))
		Expect(hosts[0].Name).To(Equal("web-01"))
		Expect(hosts[0].LastRun).ToNot(BeNil())
		Expect(hosts[0].LastRun.Playbook).To(Equal("site"))
		Expect(hosts[0].LastRun.Status).To(Equal("ok"))
		Expect(hosts[0].LastRun.RunID).ToNot(BeZero())
		Expect(hosts[0].LastRuns["site"].RunID).To(Equal(hosts[0].LastRun.RunID))
		Expect(links.HasMore).To(BeTrue())
		Expect(links.NextQS["match"]).To(Equal("WEB"))

		rec = doGet(GinkgoT(), s, "/api/v1/projects/home/hosts?match=DB-01")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		hosts, _ = decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		Expect(hosts).To(HaveLen(1))
		Expect(hosts[0].Name).To(Equal("db-01"))
	})

	It("filters the playbook list", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/playbooks?match=SITE")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		pbs, _ := decodeList[playbookInfo](GinkgoT(), rec.Body.Bytes())
		Expect(pbs).To(HaveLen(1))
		Expect(pbs[0].Name).To(Equal("site"))
	})
})

// A host-scoped run can be queued before it has a per-host recap. It is still
// part of the host's last_run payload so the UI can show it without polling
// every host's run history.
var _ = Describe("Host List With Queued Runs", func() {
	It("includes a queued run in last_run and last_runs", func() {
		st := testutil.OpenDB(GinkgoT(), "host-list-queued")
		seedRunAt(GinkgoT(), st, "home", "site", "web-01", time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC))
		Expect(st.SaveRun(context.Background(), store.RunInput{
			Run: store.RunRecord{
				Project: "home", Playbook: "other", Limit: "web-01",
				StartedAt: time.Date(2026, 11, 24, 13, 0, 0, 0, time.UTC),
				State:     store.RunStateQueued,
			},
		})).To(Succeed())
		s := newProjectServer(st)

		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/hosts?match=web-01")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		hosts, _ := decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		Expect(hosts).To(HaveLen(1))
		queued, ok := hosts[0].LastRuns["other"]
		Expect(ok).To(BeTrue(), "last_runs[other] missing: %+v", hosts[0].LastRuns)
		Expect(queued.Status).To(Equal(store.RunStateQueued))
		Expect(hosts[0].LastRun).ToNot(BeNil())
		Expect(hosts[0].LastRun.RunID).To(Equal(queued.RunID))
	})
})
