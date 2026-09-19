package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Keys that cannot be Misskey physical keys are answered 404 before either
// database is touched: no Postgres error for NUL/invalid UTF-8 (previously a
// 500), and no chance to read outside filesDir for separator-bearing keys.
func TestInvalidKeyReturns404(t *testing.T) {
	srv := &Server{} // nil State/Index/Logger: must not be reached

	targets := []string{
		"/files/%00",
		"/files/validkey123%00.png",
		"/files/%FF",
		"/files/a%2Fb",
		"/files/..%2F..%2Fetc%2Fpasswd",
	}
	for _, target := range targets {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, req)

		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want %d", target, rr.Code, http.StatusNotFound)
		}
	}
}
