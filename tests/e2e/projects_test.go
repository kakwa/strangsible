package e2e_test

import (
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Projects and Playbooks", func() {
	It("lists the synced projects with their playbooks", func() {
		s := newE2EStack(GinkgoT(), "e2e-projects")
		auth := sessionAuth(s.login(GinkgoT(), "viewer", "viewer-pw"))

		resp := s.get(GinkgoT(), "/api/v1/projects", auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		list := decodeJSON[struct {
			Data []struct {
				Name      string `json:"name"`
				Playbooks []struct {
					Name string `json:"name"`
				} `json:"playbooks"`
			} `json:"data"`
		}](GinkgoT(), resp.Body)
		Expect(list.Data).To(HaveLen(2))
		Expect(list.Data[0].Name).To(Equal("edge"))
		Expect(list.Data[1].Name).To(Equal("home"))
		home := list.Data[1]
		names := []string{}
		for _, pb := range home.Playbooks {
			names = append(names, pb.Name)
		}
		Expect(names).To(ConsistOf("site", "other"))
	})

	It("answers the project detail and the playbook list", func() {
		s := newE2EStack(GinkgoT(), "e2e-project-detail")
		auth := sessionAuth(s.login(GinkgoT(), "viewer", "viewer-pw"))

		resp := s.get(GinkgoT(), "/api/v1/projects/home", auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		detail := decodeJSON[struct {
			Name      string `json:"name"`
			Playbooks []struct {
				Name      string `json:"name"`
				Playbook  string `json:"playbook"`
				Inventory string `json:"inventory"`
			} `json:"playbooks"`
			Links map[string]string `json:"links"`
		}](GinkgoT(), resp.Body)
		Expect(detail.Name).To(Equal("home"))
		Expect(detail.Playbooks).To(HaveLen(2))
		Expect(detail.Links).ToNot(BeEmpty())

		resp = s.get(GinkgoT(), "/api/v1/projects/home/playbooks", auth)
		Expect(resp.Status).To(Equal(http.StatusOK), "body %s", resp.Body)
		playbooks := decodeJSON[struct {
			Data []struct {
				Name      string `json:"name"`
				Playbook  string `json:"playbook"`
				Inventory string `json:"inventory"`
			} `json:"data"`
		}](GinkgoT(), resp.Body)
		Expect(playbooks.Data).To(HaveLen(2))
		for _, pb := range playbooks.Data {
			Expect(pb.Playbook).ToNot(BeEmpty())
			Expect(pb.Inventory).To(Equal("inventory.ini"))
		}
	})

	It("answers unknown projects with a problem document", func() {
		s := newE2EStack(GinkgoT(), "e2e-project-404")
		auth := sessionAuth(s.login(GinkgoT(), "viewer", "viewer-pw"))

		resp := s.get(GinkgoT(), "/api/v1/projects/nope", auth)
		Expect(resp.Status).To(Equal(http.StatusNotFound), "body %s", resp.Body)
		Expect(resp.problem(GinkgoT()).Type).To(ContainSubstring("unknown-project"))
	})
})
