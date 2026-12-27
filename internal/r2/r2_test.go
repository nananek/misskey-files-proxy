package r2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nananek/misskey-files-proxy/internal/config"
)

func TestDeleteObject(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c, err := New(config.R2{
		Endpoint:        srv.URL,
		Bucket:          "bucket",
		AccessKeyID:     "id",
		SecretAccessKey: "secret",
		KeyPrefix:       "legacy/",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.DeleteObject(context.Background(), c.ObjectKey("abc123")); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if gotMethod != http.MethodDelete {
		t.Errorf("method = %q, want DELETE", gotMethod)
	}
	if want := "/bucket/legacy/abc123"; gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
}

func TestDeleteObjectReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer srv.Close()

	c, err := New(config.R2{
		Endpoint:        srv.URL,
		Bucket:          "bucket",
		AccessKeyID:     "id",
		SecretAccessKey: "secret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.DeleteObject(context.Background(), "missing"); err == nil {
		t.Fatal("DeleteObject succeeded on 403, want error")
	}
}
