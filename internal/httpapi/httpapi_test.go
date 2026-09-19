package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The trailing-path 301 re-encodes the (percent-decoded) key, so a key carrying
// CR/LF or other reserved bytes can never inject headers or change the shape of
// the redirect target.
func TestTrailingPathRedirectEscapesKey(t *testing.T) {
	srv := &Server{}

	const rawKey = "a\r\nSet-Cookie: evil"
	req := httptest.NewRequest(http.MethodGet, "/files/a%0D%0ASet-Cookie:%20evil/photo.png", nil)
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusMovedPermanently)
	}

	loc := rr.Header().Get("Location")
	if strings.ContainsAny(loc, "\r\n") {
		t.Fatalf("Location %q contains raw control bytes", loc)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse Location %q: %v", loc, err)
	}
	if want := "/files/" + rawKey; u.Path != want {
		t.Errorf("Location path = %q, want %q", u.Path, want)
	}
}

func TestTrailingPathRedirectKeepsPlainKey(t *testing.T) {
	srv := &Server{}

	req := httptest.NewRequest(http.MethodGet, "/files/abc123/photo.png", nil)
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusMovedPermanently)
	}
	if got, want := rr.Header().Get("Location"), "/files/abc123"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
}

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
