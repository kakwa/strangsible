package api

import (
	"net/http"
	"net/http/httptest"

	"github.com/kakwa/strangsible/auth"
	cfg "github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/utils/logging"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

var _ = Describe("API request logging", func() {
	It("logs 2xx at Info, 4xx at Warn, and includes method, path, status, and component", func() {
		core, logs := observer.New(zap.DebugLevel)
		srv := New(&cfg.ServerConfig{AuthDisable: true}, nil, nil, zap.New(core))
		e := srv.Routes()

		// 200 OK
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusOK))

		// 404 Not Found (unknown project)
		req404 := httptest.NewRequest(http.MethodGet, "/api/v1/projects/does-not-exist", nil)
		rec404 := httptest.NewRecorder()
		e.ServeHTTP(rec404, req404)
		Expect(rec404.Code).To(Equal(http.StatusNotFound))

		entries := logs.FilterMessage("http request").All()
		Expect(entries).To(HaveLen(2))

		Expect(entries[0].Level).To(Equal(zapcore.InfoLevel))
		f0 := entries[0].ContextMap()
		Expect(f0[logging.ComponentKey]).To(Equal(logging.ComponentAPI))
		Expect(f0["method"]).To(Equal(http.MethodGet))
		Expect(f0["path"]).To(Equal("/api/v1/health"))
		Expect(f0["status"]).To(Equal(int64(http.StatusOK)))
		Expect(f0).To(HaveKey("latency"))

		Expect(entries[1].Level).To(Equal(zapcore.WarnLevel))
		f1 := entries[1].ContextMap()
		Expect(f1[logging.ComponentKey]).To(Equal(logging.ComponentAPI))
		Expect(f1["method"]).To(Equal(http.MethodGet))
		Expect(f1["path"]).To(Equal("/api/v1/projects/does-not-exist"))
		Expect(f1["status"]).To(Equal(int64(http.StatusNotFound)))
		Expect(f1).To(HaveKey("error"))
	})

	It("logs the caller user, role, and worker token project when authenticated", func() {
		core, logs := observer.New(zap.DebugLevel)
		wt := auth.NewWorkerTokens()
		tok, err := wt.Token("acme")
		Expect(err).NotTo(HaveOccurred())

		srv := New(&cfg.ServerConfig{AuthDisable: true}, nil, &Authenticator{WorkerTokens: wt}, zap.New(core))
		e := srv.Routes()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.Header.Set("Authorization", "Bearer "+tok.Raw)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		Expect(rec.Code).To(Equal(http.StatusOK))

		entries := logs.FilterMessage("http request").All()
		Expect(entries).To(HaveLen(1))
		f := entries[0].ContextMap()
		Expect(f["user"]).To(Equal(tok.Owner))
		Expect(f["role"]).To(Equal(string(auth.RoleAdmin)))
		Expect(f["worker_token_project"]).To(Equal("acme"))
	})
})
