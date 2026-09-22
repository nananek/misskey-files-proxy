package httpapi

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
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
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, "remote-bytes")
	}))

	h := withFilesCSP(NewUpstreamProxy("unix:"+sock, nil))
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
}
