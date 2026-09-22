// Package netutil provides the listener setup shared by misskey-files-proxy's
// server: plain TCP by default, or a Unix domain socket when configured, which is
// convenient for nginx setups that talk to upstreams over a socket file instead of
// a loopback port.
package netutil

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// unixSocketPrefix is the config.ListenAddr convention for a Unix domain socket,
// e.g. "unix:/run/misskey-files-proxy/server.sock". Anything else is dialed as TCP.
const unixSocketPrefix = "unix:"

// DialContext returns a dial function for http.Transport that connects to addr, using
// the same convention as Listen: "unix:/path/to.sock" for a Unix domain socket,
// anything else as a TCP "host:port". The network/address http.Transport passes in
// are ignored, since they come from the request URL, not from where the upstream
// actually listens.
func DialContext(addr string) func(ctx context.Context, network, address string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	if path, isUnix := strings.CutPrefix(addr, unixSocketPrefix); isUnix {
		return func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", path)
		}
	}
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		return d.DialContext(ctx, "tcp", addr)
	}
}

// Listen opens the listener described by addr. If socketMode is non-empty (an octal
// string like "0660"), it's applied to the socket file after creation — nginx
// typically runs as a different user/group than this process, so the socket's
// default permissions (governed by umask) often need loosening for it to connect.
func Listen(addr, socketMode string) (net.Listener, error) {
	path, isUnix := strings.CutPrefix(addr, unixSocketPrefix)
	if !isUnix {
		return net.Listen("tcp", addr)
	}

	if err := removeStaleSocket(path); err != nil {
		return nil, fmt.Errorf("netutil: %w", err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("netutil: listen unix %q: %w", path, err)
	}

	if socketMode != "" {
		mode, err := strconv.ParseUint(socketMode, 8, 32)
		if err != nil {
			ln.Close()
			return nil, fmt.Errorf("netutil: invalid listenSocketMode %q (want an octal string like \"0660\"): %w", socketMode, err)
		}
		if err := os.Chmod(path, os.FileMode(mode)); err != nil {
			ln.Close()
			return nil, fmt.Errorf("netutil: chmod socket: %w", err)
		}
	}

	return ln, nil
}

// removeStaleSocket clears out a socket file left behind by an unclean shutdown, so
// the subsequent net.Listen doesn't fail with "address already in use". It refuses
// to remove anything that isn't actually a socket, in case the path is misconfigured
// and points at a real file.
func removeStaleSocket(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat %q: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove %q: exists and is not a socket", path)
	}
	return os.Remove(path)
}
