package httpapi

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nananek/misskey-files-proxy/internal/assets"
)

// startUnixUpstream serves h on a Unix domain socket and returns its path.
func startUnixUpstream(t *testing.T, h http.Handler) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "misskey.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

// The proxy reaches Misskey over its socket, keeps the public Host and the edge's
// X-Forwarded-* untouched, passes Misskey's status/headers/body through, and leaves
// exactly one Content-Security-Policy (ours) on the response.
func TestUpstreamProxyOverUnixSocket(t *testing.T) {
	var gotHost, gotPath, gotXFF, gotProto string
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotPath = r.Host, r.URL.Path
		gotXFF, gotProto = r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Forwarded-Proto")
		w.Header().Set("Content-Security-Policy", filesCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, "remote-bytes")
	}))

	h := withFilesHeaders(NewUpstreamProxy("unix:"+sock, nil))
	req := httptest.NewRequest(http.MethodGet, "https://misskey.example/files/webpublic-abc", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	req.Header.Set("X-Forwarded-Proto", "https")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); body != "remote-bytes" {
		t.Errorf("body = %q", body)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q", ct)
	}
	if csp := rr.Header().Values("Content-Security-Policy"); len(csp) != 1 || csp[0] != filesCSP {
		t.Errorf("Content-Security-Policy = %q, want exactly [%q]", csp, filesCSP)
	}
	if v := rr.Header().Values("X-Content-Type-Options"); len(v) != 1 || v[0] != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want exactly [nosniff]", v)
	}
	if gotHost != "misskey.example" {
		t.Errorf("upstream Host = %q, want misskey.example", gotHost)
	}
	if gotPath != "/files/webpublic-abc" {
		t.Errorf("upstream path = %q", gotPath)
	}
	if gotXFF != "203.0.113.7" || gotProto != "https" {
		t.Errorf("upstream X-Forwarded-For/Proto = %q/%q, want the edge's values unchanged", gotXFF, gotProto)
	}
}

// Misskey's redirects (e.g. a remote thumbnail to /proxy/static.webp) must reach the
// client as-is rather than being followed by the proxy.
func TestUpstreamProxyPassesRedirectThrough(t *testing.T) {
	const loc = "https://misskey.example/proxy/static.webp?url=https%3A%2F%2Fremote.example%2Fa.png&static=1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loc, http.StatusMovedPermanently)
	}))
	defer upstream.Close()

	h := NewUpstreamProxy(upstream.Listener.Addr().String(), nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/thumbnail-abc", nil))

	if rr.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", rr.Code)
	}
	if got := rr.Header().Get("Location"); got != loc {
		t.Errorf("Location = %q, want %q", got, loc)
	}
}

func TestUpstreamProxyUnreachableIs502(t *testing.T) {
	h := NewUpstreamProxy("unix:"+filepath.Join(t.TempDir(), "missing.sock"), nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/abc", nil))

	if rr.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// A successful HTML answer from upstream is not a file response (Misskey serves
// non-browser-safe uploads as application/octet-stream), so it is replaced with
// the 404 placeholder instead of being relayed under /files.
func TestUpstreamProxySuppressesHTMLResponse(t *testing.T) {
	for _, contentType := range []string{"text/html; charset=utf-8", "Text/HTML", "application/xhtml+xml", ""} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if contentType == "" {
				w.Header()["Content-Type"] = nil
			} else {
				w.Header().Set("Content-Type", contentType)
			}
			w.Header().Set("ETag", `"abc"`)
			_, _ = io.WriteString(w, "<!doctype html><title>app</title>")
		}))

		h := withFilesHeaders(NewUpstreamProxy(upstream.Listener.Addr().String(), nil))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/somekey", nil))
		upstream.Close()

		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", contentType, rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "image/png" {
			t.Errorf("%s: Content-Type = %q, want image/png", contentType, ct)
		}
		if !bytes.Equal(rr.Body.Bytes(), assets.Placeholder) {
			t.Errorf("%s: body is not the placeholder image", contentType)
		}
		if got := rr.Header().Get("Content-Length"); got != strconv.Itoa(rr.Body.Len()) {
			t.Errorf("%s: Content-Length = %q, body is %d bytes", contentType, got, rr.Body.Len())
		}
		if etag := rr.Header().Get("ETag"); etag != "" {
			t.Errorf("%s: ETag = %q, want it dropped", contentType, etag)
		}
	}
}

// Non-HTML file bytes and HTML-bodied redirects pass through unchanged.
func TestUpstreamProxyPassesFileAndRedirectThrough(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/files/redirect-key" {
			http.Redirect(w, r, "/proxy/static.webp", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "<html>uploaded bytes</html>")
	}))
	defer upstream.Close()

	h := NewUpstreamProxy(upstream.Listener.Addr().String(), nil)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/upload-key", nil))
	if rr.Code != http.StatusOK || rr.Body.String() != "<html>uploaded bytes</html>" {
		t.Errorf("file response = %d %q, want 200 with the uploaded bytes", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/redirect-key", nil))
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/proxy/static.webp" {
		t.Errorf("redirect response = %d Location %q, want 302 to /proxy/static.webp", rr.Code, rr.Header().Get("Location"))
	}
}

// HTML is suppressed on error responses and with an empty Content-Type too,
// and no upstream header survives the replacement. Upper 4xx/2xx catch-all
// HTML still becomes the 404 placeholder; 5xx keeps its status and is never
// cached. HEAD keeps the placeholder's Content-Length.
func TestUpstreamProxySuppressesErrorHTMLResponse(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status          int
		contentType     string
		method          string
		upstreamNoStore bool
		wantStatus      int
		wantCache       string
	}{
		{"error html", http.StatusInternalServerError, "text/html", http.MethodGet, false, http.StatusInternalServerError, "no-store"},
		{"server error empty content type", http.StatusServiceUnavailable, "", http.MethodGet, true, http.StatusServiceUnavailable, "no-store"},
		{"not found html", http.StatusNotFound, "text/html; charset=utf-8", http.MethodGet, false, http.StatusNotFound, "max-age=86400"},
		{"not found html no-store preserved", http.StatusNotFound, "text/html", http.MethodGet, true, http.StatusNotFound, "no-store"},
		{"empty content type", http.StatusOK, "", http.MethodGet, false, http.StatusNotFound, "max-age=86400"},
		{"head html", http.StatusOK, "text/html", http.MethodHead, false, http.StatusNotFound, "max-age=86400"},
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = []string{tc.contentType}
			w.Header().Set("Refresh", "0; url=/elsewhere")
			w.Header().Set("Location", "/elsewhere")
			if tc.upstreamNoStore {
				w.Header().Set("Cache-Control", "no-store")
			}
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, "<!doctype html><title>app</title>")
		}))

		h := withFilesHeaders(NewUpstreamProxy(upstream.Listener.Addr().String(), nil))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(tc.method, "/files/somekey", nil))
		upstream.Close()

		if rr.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", tc.name, rr.Code, tc.wantStatus)
		}
		if got := rr.Header().Get("Cache-Control"); got != tc.wantCache {
			t.Errorf("%s: Cache-Control = %q, want %q", tc.name, got, tc.wantCache)
		}
		if got := rr.Header().Get("Refresh"); got != "" {
			t.Errorf("%s: Refresh = %q, want it dropped", tc.name, got)
		}
		if got := rr.Header().Get("Location"); got != "" {
			t.Errorf("%s: Location = %q, want it dropped", tc.name, got)
		}
		if got := rr.Header().Get("Content-Length"); got != strconv.Itoa(len(assets.Placeholder)) {
			t.Errorf("%s: Content-Length = %q, want %d", tc.name, got, len(assets.Placeholder))
		}
		if got := rr.Header().Get("Content-Type"); got != "image/png" {
			t.Errorf("%s: Content-Type = %q, want image/png", tc.name, got)
		}
		if tc.method == http.MethodGet && !bytes.Equal(rr.Body.Bytes(), assets.Placeholder) {
			t.Errorf("%s: body is not the placeholder image", tc.name)
		}
	}
}
