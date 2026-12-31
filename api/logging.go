package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/moogar0880/problems"
)

// requestLoggerMiddleware logs each HTTP request with method, path, status,
// latency, remote IP, and authenticated user (when present).
func (s *Server) requestLoggerMiddleware(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		start := time.Now()
		err := next(c)

		status := responseStatus(c, err)
		req := c.Request()
		fields := []any{
			"method", req.Method,
			"path", req.URL.Path,
			"status", status,
			"latency", time.Since(start),
			"remote_ip", c.RealIP(),
		}
		id := FromRequest(req)
		if id.User != "" {
			fields = append(fields, "user", id.User)
		}
		if id.Role != "" {
			fields = append(fields, "role", string(id.Role))
		}
		if id.WorkerToken != "" {
			fields = append(fields, "worker_token_project", id.WorkerToken)
		}
		if err != nil {
			fields = append(fields, "error", err.Error())
		}

		switch {
		case status >= http.StatusInternalServerError:
			s.logger.Errorw("http request", fields...)
		case status >= http.StatusBadRequest:
			s.logger.Warnw("http request", fields...)
		default:
			s.logger.Infow("http request", fields...)
		}
		return err
	}
}

func responseStatus(c *echo.Context, err error) int {
	if err != nil {
		var p *problems.Problem
		if errors.As(err, &p) {
			return p.Status
		}
		var he *echo.HTTPError
		if errors.As(err, &he) {
			return he.Code
		}
		return http.StatusInternalServerError
	}
	if resp, unwrapErr := echo.UnwrapResponse(c.Response()); unwrapErr == nil && resp.Status != 0 {
		return resp.Status
	}
	return http.StatusOK
}
