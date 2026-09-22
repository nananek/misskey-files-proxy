package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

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
		// Routes already sets the /files Content-Security-Policy on every response;
		// Misskey sets the same one, so drop its copy rather than send it twice.
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("Content-Security-Policy")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Error("upstream request failed", "path", r.URL.Path, "err", err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
}
