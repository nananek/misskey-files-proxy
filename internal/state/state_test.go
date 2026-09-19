package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreLookupAndMarkMigrated(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.sqlite3")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	rec, err := st.Lookup(ctx, "unknown-key")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if rec != nil {
		t.Fatalf("expected nil for unmigrated key, got %+v", rec)
	}

	want := MigratedFile{
		AccessKey:   "abc123",
		R2Key:       "legacy/abc123",
		ContentType: "image/webp",
		Size:        42,
		MigratedAt:  time.Now().UTC().Truncate(time.Second),
	}
	if err := st.MarkMigrated(ctx, want); err != nil {
		t.Fatalf("MarkMigrated: %v", err)
	}

	got, err := st.Lookup(ctx, "abc123")
	if err != nil {
		t.Fatalf("Lookup after migrate: %v", err)
	}
	if got == nil {
		t.Fatal("expected a record after MarkMigrated, got nil")
	}
	if got.R2Key != want.R2Key || got.ContentType != want.ContentType || got.Size != want.Size {
		t.Errorf("got %+v, want %+v", *got, want)
	}

	// Idempotent re-migration should overwrite, not error or duplicate.
	want.R2Key = "legacy/abc123-v2"
	if err := st.MarkMigrated(ctx, want); err != nil {
		t.Fatalf("MarkMigrated overwrite: %v", err)
	}
	got, err = st.Lookup(ctx, "abc123")
	if err != nil {
		t.Fatalf("Lookup after overwrite: %v", err)
	}
	if got.R2Key != "legacy/abc123-v2" {
		t.Errorf("expected overwritten r2_key, got %q", got.R2Key)
	}
}

func TestStoreReopenPersists(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.sqlite3")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.MarkMigrated(ctx, MigratedFile{
		AccessKey: "persisted", R2Key: "legacy/persisted", ContentType: "image/png", Size: 1, MigratedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("MarkMigrated: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()

	got, err := st2.Lookup(ctx, "persisted")
	if err != nil {
		t.Fatalf("Lookup after reopen: %v", err)
	}
	if got == nil {
		t.Fatal("expected persisted record to survive reopen")
	}
}
