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

// The group query parameter filters the host list by inventory group. The
// column holds comma-separated names in the database and is split into the
// record's Groups list on read, so the filter matches on the split values.
var _ = Describe("Host List Group Filter", func() {
	var s *api.Server

	BeforeEach(func() {
		dsn := testutil.TestDSN(GinkgoT(), "group-filter")
		st, err := store.Open(context.Background(), dsn)
		Expect(err).ToNot(HaveOccurred())

		base := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
		seedRunAt(GinkgoT(), st, "home", "site", "web1", base)
		seedRunAt(GinkgoT(), st, "home", "site", "web2", base.Add(time.Hour))
		seedRunAt(GinkgoT(), st, "home", "site", "db1", base.Add(2*time.Hour))

		// Groups are written by the inventory sync, not by run recaps: set the
		// column directly on the rows SaveRun created.
		db := testutil.SQLDB(GinkgoT(), dsn)
		for name, groups := range map[string]string{
			"web1": "all,web",
			"web2": "all,web,nginx",
			"db1":  "all,db",
		} {
			_, err := db.Exec("UPDATE hosts SET groups = $1 WHERE name = $2", groups, name)
			Expect(err).ToNot(HaveOccurred(), "set groups on %s", name)
		}

		s = newProjectServer(st)
	})

	hostNames := func(query string) []string {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/hosts"+query)
		Expect(rec.Code).To(Equal(http.StatusOK), "GET hosts%s (body %s)", query, rec.Body.String())
		hosts, _ := decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		names := make([]string, 0, len(hosts))
		for _, h := range hosts {
			names = append(names, h.Name)
		}
		return names
	}

	It("returns every host with its groups when unfiltered", func() {
		Expect(hostNames("")).To(HaveLen(3))
	})

	It("filters hosts by inventory group", func() {
		rec := doGet(GinkgoT(), s, "/api/v1/projects/home/hosts?group=web")
		Expect(rec.Code).To(Equal(http.StatusOK), "body %s", rec.Body.String())
		hosts, _ := decodeList[store.HostRecord](GinkgoT(), rec.Body.Bytes())
		Expect(hosts).To(HaveLen(2))
		Expect(hosts[0].Name).To(Equal("web1"))
		Expect(hosts[1].Name).To(Equal("web2"))
		for _, h := range hosts {
			Expect(len(h.Groups)).To(BeNumerically(">=", 2), "%s groups = %v", h.Name, h.Groups)
		}
	})

	It("returns every host for a group shared by all hosts", func() {
		Expect(hostNames("?group=all")).To(HaveLen(3))
	})

	It("returns an empty page for a group with no members", func() {
		Expect(hostNames("?group=absent")).To(BeEmpty())
	})

	It("composes the group filter with the name match filter", func() {
		Expect(hostNames("?match=web1&group=db")).To(BeEmpty())
		Expect(hostNames("?match=web&group=web")).To(HaveLen(2))
	})
})
