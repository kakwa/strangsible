package api

import (
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
)

var _ = Describe("problem type URLs", func() {
	It("points at the configured problem_docs_url", func() {
		New(&cfg.ServerConfig{ProblemDocsURL: "https://example.com/problems.md"},
			&controller.Controller{}, nil, zap.NewNop())
		want := "https://example.com/problems.md#unknown-project"
		Expect(problemType("unknown-project")).To(Equal(want))
		Expect(errUnknownProject("acme").Type).To(Equal(want))
	})

	It("falls back to the repository docs when problem_docs_url is unset", func() {
		New(&cfg.ServerConfig{}, &controller.Controller{}, nil, zap.NewNop())
		Expect(problemType("internal")).To(Equal(defaultProblemDocsBase + "#internal"))
	})
})
