package api_test

import (
	"net/http"
	"net/url"
	"time"

	"github.com/kakwa/strangsible/model"
	"github.com/kakwa/strangsible/tests/testutil"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// Listing responses are envelopes everywhere. The host-scoped runs URL is the
// one the UI polls most often, so exercise its full next/prev walk here.
var _ = Describe("Host Runs Pagination Envelope", func() {
	It("walks next and prev across the host-scoped run pages", func() {
		st := testutil.OpenDB(GinkgoT(), "api-pagination")
		base := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
		for i := range 3 {
			seedRunAt(GinkgoT(), st, "home", "site", "web1", base.Add(time.Duration(i)*time.Hour))
		}
		s := newProjectServer(st)
		path := "/api/v1/projects/home/playbooks/site/hosts/web1/runs"

		first := doGet(GinkgoT(), s, path+"?limit=1")
		Expect(first.Code).To(Equal(http.StatusOK), "GET %s (body %s)", path, first.Body.String())
		runs, links := decodeList[store.HostRunRecord](GinkgoT(), first.Body.Bytes())
		Expect(runs).To(HaveLen(1))
		Expect(links.HasMore).To(BeTrue())
		Expect(links.Limit).To(Equal(1))
		Expect(links.NextQS["limit"]).To(Equal("1"))
		Expect(links.NextQS["cursor"]).ToNot(BeEmpty())
		Expect(links.Self).ToNot(BeEmpty())
		Expect(links.First).ToNot(BeEmpty())
		Expect(links.Next).ToNot(BeEmpty())
		Expect(links.Prev).To(BeEmpty())
		parsed, err := url.Parse(links.Next)
		Expect(err).ToNot(HaveOccurred())
		Expect(parsed.Query().Get("cursor")).ToNot(BeEmpty())

		second := doGet(GinkgoT(), s, path+"?"+encodeQS(links.NextQS))
		Expect(second.Code).To(Equal(http.StatusOK), "body %s", second.Body.String())
		secondRuns, secondLinks := decodeList[store.HostRunRecord](GinkgoT(), second.Body.Bytes())
		Expect(secondRuns).To(HaveLen(1))
		Expect(secondRuns[0].RunID).To(Equal(runs[0].RunID - 1))
		Expect(secondLinks.Prev).ToNot(BeEmpty())
		Expect(secondLinks.PrevQS["cursor"]).ToNot(BeEmpty())

		back := doGet(GinkgoT(), s, path+"?"+encodeQS(secondLinks.PrevQS))
		Expect(back.Code).To(Equal(http.StatusOK), "body %s", back.Body.String())
		backRuns, _ := decodeList[store.HostRunRecord](GinkgoT(), back.Body.Bytes())
		Expect(backRuns).To(HaveLen(1))
		Expect(backRuns[0].RunID).To(Equal(runs[0].RunID))
	})
})

func encodeQS(values map[string]string) string {
	q := url.Values{}
	for k, v := range values {
		q.Set(k, v)
	}
	return q.Encode()
}
