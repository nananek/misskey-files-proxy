// Package httpapi implements the /files/* HTTP routes, replicating the parts of
// Misskey's own FileServerService that matter for storedInternal drive files, plus
// the 302-redirect path for keys already migrated to R2.
//
// Note that serving never needs R2 write credentials or the AWS SDK: once a key is
// migrated, all this package needs is the public base URL to redirect to. Only the
// migrate command (internal/r2) needs actual R2 credentials.
package httpapi

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/assets"
	"github.com/nananek/misskey-files-proxy/internal/driveindex"
	"github.com/nananek/misskey-files-proxy/internal/localstore"
	"github.com/nananek/misskey-files-proxy/internal/state"
)

// Server wires together the drive_file index, the migration state store, and the
// local ./files directory to answer /files/* requests.
type Server struct {
	FilesDir      string
	Index         *driveindex.Index
	State         *state.Store
	PublicBaseURL string
	Logger        *slog.Logger

	// Upstream, if non-nil, receives /files/:key requests for keys this tool doesn't
	// own (see NewUpstreamProxy). If nil, those are answered 404/204 locally.
	Upstream http.Handler
}

// filesCSP mirrors the Content-Security-Policy Misskey's own FileServerService sets
// unconditionally (via a fastify onRequest hook, i.e. on every response regardless of
// status code) for everything under /files: since served bytes are attacker-supplied
// (arbitrary uploads), this keeps a served SVG/HTML from executing script or loading
// anything cross-origin if it's ever opened directly rather than embedded.
const filesCSP = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'"

// Routes builds the HTTP handler for all routes this tool serves.
//
// Patterns are registered without a method prefix (matching any method) and each
// handler enforces GET/HEAD itself: mixing method-specific wildcards with a
// method-specific literal at an overlapping path (e.g. "HEAD /files/{key}" vs.
// "GET /files/app-default.jpg") trips net/http.ServeMux's ambiguity check at
// registration time, since it can no longer tell which is more specific.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/files/app-default.jpg", getOrHead(s.handleAppDefault))
	mux.HandleFunc("/files/{key}", getOrHead(s.handleKey))
	mux.HandleFunc("/files/{key}/{rest...}", getOrHead(s.handleKeyWithTrailingPath))
	return withFilesCSP(mux)
}

func withFilesCSP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", filesCSP)
		next.ServeHTTP(w, r)
	})
}

// getOrHead rejects any method other than GET/HEAD before delegating; net/http
// itself takes care of not writing a body for HEAD requests handled via
// http.ServeContent or an explicit method check like serveNotFound's.
func getOrHead(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		h(w, r)
	}
}

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// handleAppDefault mirrors FileServerService's fixed /files/app-default.jpg route,
// including its Content-Type: image/jpeg quirk regardless of the actual asset bytes.
func (s *Server) handleAppDefault(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(assets.Placeholder))
}

// handleKeyWithTrailingPath mirrors Misskey's `/files/:key/*` -> 301 to the
// canonical `/files/:key`, preserving old URLs that had a filename appended.
func (s *Server) handleKeyWithTrailingPath(w http.ResponseWriter, r *http.Request) {
	// PathValue is percent-decoded, so re-encode it: the target must stay a
	// single path segment and must not carry raw control bytes (CR/LF) into
	// the Location header.
	http.Redirect(w, r, "/files/"+url.PathEscape(r.PathValue("key")), http.StatusMovedPermanently)
}

// handleKey is the main entry point: redirect to R2 if already migrated, otherwise
// resolve against Misskey's drive_file table and stream from local disk. Keys that
// are neither go to Upstream when one is configured.
func (s *Server) handleKey(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	ctx := r.Context()

	// A key that cannot be one of Misskey's physical keys can never match a
	// drive_file row either, so answer 404 up front. This also keeps invalid
	// UTF-8/NUL out of the Postgres query, where it would otherwise surface as
	// SQLSTATE 22021 and a 500.
	if !localstore.ValidKey(key) {
		serveNotFound(w, r)
		return
	}

	rec, err := s.State.Lookup(ctx, key)
	if err != nil {
		s.logger().Error("state lookup failed", "key", key, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if rec != nil {
		http.Redirect(w, r, s.PublicBaseURL+"/"+rec.R2Key, http.StatusFound)
		return
	}

	resolved, err := s.Index.ResolveByKey(ctx, key)
	if err != nil {
		if errors.Is(err, driveindex.ErrNotFound) {
			if s.Upstream != nil {
				s.Upstream.ServeHTTP(w, r)
				return
			}
			serveNotFound(w, r)
			return
		}
		s.logger().Error("drive index lookup failed", "key", key, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if !resolved.StoredInternal {
		// Not backed by a local file we know how to serve: either it's a remote/isLink
		// federation file or it's already using Misskey's own built-in object storage.
		// Misskey knows what to do with both (e.g. fetching an isLink file's uri on the
		// fly), so hand it over when we can.
		if s.Upstream != nil {
			s.Upstream.ServeHTTP(w, r)
			return
		}
		// Otherwise mirror Misskey's own "unavailable" fallback.
		w.Header().Set("Cache-Control", "max-age=86400")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if err := localstore.ServeStoredFile(w, r, s.FilesDir, key, resolved.Meta); err != nil {
		s.logger().Warn("stored file missing on disk despite drive_file row", "key", key, "err", err)
		serveNotFound(w, r)
		return
	}
}

func serveNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write(assets.Placeholder)
	}
}
