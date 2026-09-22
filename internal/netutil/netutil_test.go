package netutil

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestListenTCP(t *testing.T) {
	ln, err := Listen("127.0.0.1:0", "")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()
	if _, ok := ln.Addr().(*net.TCPAddr); !ok {
		t.Errorf("expected a TCP listener, got %T", ln.Addr())
	}
}

func TestListenUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sock")
	ln, err := Listen("unix:"+path, "0660")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer ln.Close()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("expected a socket file at %s", path)
	}
	if perm := fi.Mode().Perm(); perm != 0o660 {
		t.Errorf("socket mode = %o, want 0660", perm)
	}
}

func TestListenUnixSocketInvalidMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sock")
	if _, err := Listen("unix:"+path, "not-octal"); err == nil {
		t.Fatal("expected an error for an invalid listenSocketMode")
	}
}

func TestListenRefusesToClobberNonSocketFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(path, []byte("important data"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if _, err := Listen("unix:"+path, ""); err == nil {
		t.Fatal("expected Listen to refuse clobbering a non-socket file")
	}

	data, err := os.ReadFile(path)
	if err != nil || string(data) != "important data" {
		t.Fatalf("file was modified: data=%q err=%v", data, err)
	}
}

func TestListenRemovesStaleSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stale.sock")

	addr, err := net.ResolveUnixAddr("unix", path)
	if err != nil {
		t.Fatalf("ResolveUnixAddr: %v", err)
	}
	orphan, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	// Simulate a process that died without cleaning up: close the listener but
	// leave the socket file behind, the way a crash (rather than a graceful
	// shutdown) would.
	orphan.SetUnlinkOnClose(false)
	if err := orphan.Close(); err != nil {
		t.Fatalf("close orphan: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected orphaned socket file to still exist: %v", err)
	}

	ln, err := Listen("unix:"+path, "")
	if err != nil {
		t.Fatalf("Listen should have cleaned up the stale socket: %v", err)
	}
	defer ln.Close()
}

func TestDialContextUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "up.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// The network/address arguments come from the request URL and must be ignored.
	conn, err := DialContext("unix:"+path)(t.Context(), "tcp", "upstream:80")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	defer conn.Close()
	if conn.RemoteAddr().Network() != "unix" {
		t.Errorf("dialed %s, want unix", conn.RemoteAddr().Network())
	}
}

func TestDialContextTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	conn, err := DialContext(ln.Addr().String())(t.Context(), "tcp", "upstream:80")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	defer conn.Close()
	if got := conn.RemoteAddr().String(); got != ln.Addr().String() {
		t.Errorf("dialed %s, want %s", got, ln.Addr())
	}
}
