package httpapi

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/assets"
	"github.com/nananek/misskey-files-proxy/internal/netutil"
)

// forwardedHeaders are passed through from the inbound request as-is. The edge in
// front of this tool (nginx, cloudflared) already filled them in with the real
// client and scheme; httputil.ProxyRequest.SetXForwarded would overwrite them with
// this hop's view (the edge's address, plain http).
var forwardedHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

// NewUpstreamProxy returns a reverse proxy to Misskey itself, listening at addr
// ("host:port", or "unix:/path/to.sock"). Server uses it for /files/:key requests
// it doesn't own, so that the edge can keep routing all of /files/* here while
// Misskey still answers for everything this tool doesn't reimplement.
func NewUpstreamProxy(addr string, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	// Only used to pick the scheme and to key the connection pool; DialContext
	// decides where connections actually go, and the Host header is the inbound one.
	target := &url.URL{Scheme: "http", Host: "upstream"}

	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			for _, h := range forwardedHeaders {
				if v, ok := pr.In.Header[h]; ok {
					pr.Out.Header[h] = v
				}
			}
		},
		Transport: &http.Transport{
			DialContext: netutil.DialContext(addr),
			// Misskey downloads an isLink file's uri before answering, so allow for a
			// slow remote server.
			ResponseHeaderTimeout: 60 * time.Second,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
		},
		// Routes already sets the /files Content-Security-Policy and nosniff on
		// every response; drop upstream's copies rather than send them twice.
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("Content-Security-Policy")
			res.Header.Del("X-Content-Type-Options")
			suppressHTMLResponse(res)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Error("upstream request failed", "path", r.URL.Path, "err", err)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}

// suppressHTMLResponse replaces an HTML upstream response with the same 404
// placeholder serveNotFound sends. Misskey's file server never answers a
// /files key with HTML (uploads that are not browser-safe types are served as
// application/octet-stream), so HTML here means the request fell through to
// the web client's catch-all page instead of the file routes; relaying that
// document under /files would put an HTML page on the file origin. That holds
// for error responses too, not just successful ones. Redirects are left alone
// even though their bodies are HTML, as are responses with no body to speak
// of (204, 304).
func suppressHTMLResponse(res *http.Response) {
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return
	}
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified {
		return
	}
	// A missing or empty Content-Type is suppressed too: relayed as-is, the
	// response would be content-sniffed by the next hop or the browser.
	// Legitimate file responses always carry one.
	suppress := true
	for _, contentType := range res.Header.Values("Content-Type") {
		mediaType, _, _ := strings.Cut(contentType, ";")
		switch strings.ToLower(strings.TrimSpace(mediaType)) {
		case "":
			// Still no usable type; keep looking at any further values.
		case "text/html", "application/xhtml+xml":
			suppress = true
		default:
			suppress = false
		}
		if suppress && strings.TrimSpace(mediaType) != "" {
			break
		}
	}
	if !suppress {
		return
	}

	isServerError := res.StatusCode >= 500
	upstreamNoStore := hasNoStore(res.Header)

	// HEAD answers carry the placeholder's length but no body, matching GET.
	body := assets.Placeholder
	if res.Request != nil && res.Request.Method == http.MethodHead {
		body = nil
	}
	res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(assets.Placeholder))
	if !isServerError {
		res.StatusCode = http.StatusNotFound
		res.Status = strconv.Itoa(http.StatusNotFound) + " " + http.StatusText(http.StatusNotFound)
	}
	res.Trailer = nil
	// Drop every upstream header rather than enumerating the dangerous ones:
	// the placeholder response needs none of them.
	for h := range res.Header {
		delete(res.Header, h)
	}
	res.Header.Set("Content-Type", "image/png")
	switch {
	case isServerError:
		// Keep the upstream status, but never cache a transient error response.
		res.Header.Set("Cache-Control", "no-store")
	case upstreamNoStore:
		res.Header.Set("Cache-Control", "no-store")
	default:
		res.Header.Set("Cache-Control", "max-age=86400")
	}
	res.Header.Set("Content-Length", strconv.Itoa(len(assets.Placeholder)))
}

func hasNoStore(header http.Header) bool {
	for _, value := range header.Values("Cache-Control") {
		for _, directive := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
				return true
			}
		}
	}
	return false
}
