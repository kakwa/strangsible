package jobworker

import (
	"context"

	"encoding/json"
	"github.com/kakwa/strangsible/controller/jobprotocol"
	"os"
	"strings"
	"testing"

	store "github.com/kakwa/strangsible/model"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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
		_, cleanup, err := s.injectExternalFacts(jobprotocol.RunArgs{Project: "home", ExternalFacts: true}, []string{})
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
		got, cleanup, err := s.injectExternalFacts(jobprotocol.RunArgs{Project: "home", ExternalFacts: true}, base)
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
		got, cleanup, err := s.injectExternalFacts(jobprotocol.RunArgs{Project: "home", ExternalFacts: true}, base)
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
		_, cleanup, err := s.injectExternalFacts(jobprotocol.RunArgs{Project: "home", ExternalFacts: true}, []string{})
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
