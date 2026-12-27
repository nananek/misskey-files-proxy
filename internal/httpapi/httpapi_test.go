package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/driveindex"
	"github.com/nananek/misskey-files-proxy/internal/localstore"
	"github.com/nananek/misskey-files-proxy/internal/state"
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

// Every /files response carries nosniff, whichever path answers it, so served
// upload bytes are never re-interpreted as a more active content type.
func TestFilesResponsesCarryNosniff(t *testing.T) {
	srv := &Server{}

	for _, target := range []string{"/files/app-default.jpg", "/files/%00", "/files/abc/photo.png"} {
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
		if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", target, got)
		}
	}
}

type fakeDriveIndex struct {
	resolved driveindex.ResolvedFile
	err      error
}

func (f fakeDriveIndex) ResolveByKey(context.Context, string) (driveindex.ResolvedFile, error) {
	return f.resolved, f.err
}

// A migrated key redirects only while its drive_file row still exists; once the
// row is gone the answer is the 404 placeholder, not the public object URL. A
// database error is not a deletion, so the redirect still happens then.
func TestMigratedKeyRedirectRequiresDriveRow(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer st.Close()
	if err := st.MarkMigrated(context.Background(), state.MigratedFile{
		AccessKey:   "migrated-key",
		R2Key:       "migrated-key",
		ContentType: "image/png",
		Size:        1,
		MigratedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("MarkMigrated: %v", err)
	}

	cases := []struct {
		name       string
		index      fakeDriveIndex
		wantStatus int
	}{
		{"row exists", fakeDriveIndex{resolved: driveindex.ResolvedFile{StoredInternal: true}}, http.StatusFound},
		{"row deleted", fakeDriveIndex{err: driveindex.ErrNotFound}, http.StatusNotFound},
		{"database error", fakeDriveIndex{err: errors.New("connection refused")}, http.StatusFound},
	}
	for _, c := range cases {
		srv := &Server{Index: c.index, State: st, PublicBaseURL: "https://files.example"}
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/migrated-key", nil))

		if rr.Code != c.wantStatus {
			t.Errorf("%s: status = %d, want %d", c.name, rr.Code, c.wantStatus)
		}
		if c.wantStatus == http.StatusFound {
			if got, want := rr.Header().Get("Location"), "https://files.example/migrated-key"; got != want {
				t.Errorf("%s: Location = %q, want %q", c.name, got, want)
			}
		} else if loc := rr.Header().Get("Location"); loc != "" {
			t.Errorf("%s: Location = %q, want none", c.name, loc)
		}
	}
}

func openTestState(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// Missing and non-regular files stay cacheable 404s, while other filesystem
// errors are 500 with no-store so a transient failure is not cached for a day.
func TestStoredFileErrorsDistinguishNotFoundFromTransient(t *testing.T) {
	filesDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(filesDir, "dir-key"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filesDir, "regular-key"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		key        string
		wantStatus int
		wantCache  string
	}{
		{"missing", "missing-key", http.StatusNotFound, "max-age=86400"},
		{"non-regular", "dir-key", http.StatusNotFound, "max-age=86400"},
		{"filesystem error", strings.Repeat("a", 300), http.StatusInternalServerError, "no-store"},
	}
	for _, c := range cases {
		srv := &Server{
			FilesDir: filesDir,
			State:    openTestState(t),
			Index: fakeDriveIndex{resolved: driveindex.ResolvedFile{
				StoredInternal: true,
				Meta:           localstore.FileMeta{Role: localstore.RoleOriginal, Name: "x.txt", Mime: "text/plain"},
			}},
		}
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/"+c.key, nil))

		if rr.Code != c.wantStatus {
			t.Errorf("%s: status = %d, want %d", c.name, rr.Code, c.wantStatus)
		}
		if got := rr.Header().Get("Cache-Control"); got != c.wantCache {
			t.Errorf("%s: Cache-Control = %q, want %q", c.name, got, c.wantCache)
		}
	}
}

// State and index failures carry no-store so a transient DB error is not cached.
func TestServerErrorsHaveNoStore(t *testing.T) {
	t.Run("state lookup failure", func(t *testing.T) {
		st := openTestState(t)
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		srv := &Server{State: st, Index: fakeDriveIndex{}}
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/some-key", nil))
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})

	t.Run("drive index failure", func(t *testing.T) {
		srv := &Server{
			State: openTestState(t),
			Index: fakeDriveIndex{err: errors.New("postgres unavailable")},
		}
		rr := httptest.NewRecorder()
		srv.Routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/files/some-key", nil))
		if rr.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})
}
