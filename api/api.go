package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/controller"
	"github.com/kakwa/strangsible/ui"
	"github.com/kakwa/strangsible/utils/logging"
	"github.com/labstack/echo/v5"
	echoSwagger "github.com/swaggo/echo-swagger/v2"
	swag "github.com/swaggo/swag/v2"
	"go.uber.org/zap"

	_ "github.com/kakwa/strangsible/api/docs" // swag-generated OpenAPI module
)

type Server struct {
	cfg        *cfg.ServerConfig
	ctl        *controller.Controller
	authn      *Authenticator
	e          *echo.Echo
	sessions   auth.SessionStore
	authOn     bool
	syncing    func() bool
	logger     *zap.SugaredLogger
	authLogger *zap.SugaredLogger
}

// SetSyncState registers a probe the health endpoint consults: while it
// reports true the server answers "reloading" instead of "ok".
func (s *Server) SetSyncState(probe func() bool) {
	s.syncing = probe
}

// Instantiate a server object with its deps
// Server needs to be initialized (Routes(), etc) and started separately
func New(serverCfg *cfg.ServerConfig, ctl *controller.Controller, authn *Authenticator, logger *zap.Logger) *Server {
	if ctl == nil {
		ctl = &controller.Controller{}
	}
	if authn == nil {
		authn = &Authenticator{}
	}

	docsBase := strings.TrimSpace(serverCfg.ProblemDocsURL)
	if docsBase == "" {
		docsBase = defaultProblemDocsBase
	}
	problemDocsBase = docsBase
	return &Server{
		cfg:        serverCfg,
		ctl:        ctl,
		authn:      authn,
		logger:     logging.WithComponent(logger, logging.ComponentAPI),
		authLogger: logging.WithComponent(logger, logging.ComponentAuth),
	}
}

// Setup the routes of the api, ui and documention
func (s *Server) Routes() *echo.Echo {
	s.initAuth()

	e := echo.New()
	e.HTTPErrorHandler = apiErrorHandler
	e.Use(s.authMiddleware)

	s.registerAPIRoutes(e)

	// Machine-readable API description and Swagger UI. Both are public: the
	// spec describes the routes but exposes no project data itself.
	s.registerDocsRoutes(e)

	// The UI owns every path not claimed by an API route.
	e.Any("/*", echo.WrapHandler(spaHandler(uiFS)))
	s.e = e
	return e
}

// swagger documentation serving
func (s *Server) registerDocsRoutes(e *echo.Echo) {
	e.GET(apiPrefix+"/openapi.json", func(c *echo.Context) error {
		doc, err := swag.ReadDoc()
		if err != nil {
			return c.JSON(http.StatusInternalServerError, apiError{
				Type:   problemType("internal"),
				Title:  "Internal server error",
				Status: http.StatusInternalServerError,
				Detail: err.Error(),
			})
		}
		return c.Blob(http.StatusOK, "application/json", []byte(doc))
	})

	ui := echoSwagger.EchoWrapHandlerV3(echoSwagger.URL(apiPrefix + "/openapi.json"))
	// echo-swagger expects /api/docs/index.html; /api/docs is the documented
	// short form, so serve the same handler with a rewritten RequestURI.
	e.GET("/api/docs", func(c *echo.Context) error {
		r := c.Request()
		saved := r.RequestURI
		r.RequestURI = "/api/docs/index.html"
		defer func() { r.RequestURI = saved }()
		return ui(c)
	})
	e.GET("/api/docs/*", ui)
}

// uiFS is the built web UI, embedded in the binary at compile time
// (see package ui), rooted at ui/dist.
var uiFS = func() fs.FS {
	ui, err := fs.Sub(ui.FS, "dist")
	if err != nil {
		// dist is embedded at compile time and always present.
		panic(err)
	}
	return ui
}()

// spaHandler serves the ui static files from uiFS
// It's the SPA catch all for unconfigured/non API routes.
func spaHandler(uifs fs.FS) http.Handler {
	files := http.FileServer(http.FS(uifs))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		if name == "" {
			name = "."
		}
		if f, err := uifs.Open(name); err == nil {
			defer f.Close() //nolint:errcheck // best-effort close of the probe file
			if st, err := f.Stat(); err == nil && !st.IsDir() {
				files.ServeHTTP(w, r)
				return
			}
		}
		http.ServeFileFS(w, r, uifs, "index.html")
	})
}

// Start the server, optionally with tls
func (s *Server) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// The goroutine wakes when ctx is done, at which point ctx can no longer
	// be used, so the shutdown derives its own deadline from Background.
	go func() { //nolint:gosec // G118: ctx is canceled by the time the shutdown runs
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	var err error
	if s.cfg.TLS.Enabled {
		err := srv.ListenAndServeTLS(s.cfg.TLS.CertFile, s.cfg.TLS.KeyFile) //nolint:gosec // G118: TLS enabled by configuration
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
	} else {
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
	}
	return err
}
