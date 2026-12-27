package state

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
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

	second := MigratedFile{
		AccessKey:   "def456",
		R2Key:       "legacy/def456",
		ContentType: "image/png",
		Size:        7,
		MigratedAt:  time.Now().UTC().Truncate(time.Second),
	}
	if err := st.MarkMigrated(ctx, second); err != nil {
		t.Fatalf("MarkMigrated second: %v", err)
	}
	list, err := st.ListMigrated(ctx)
	if err != nil {
		t.Fatalf("ListMigrated: %v", err)
	}
	if len(list) != 2 || list[0].AccessKey != "abc123" || list[1].AccessKey != "def456" {
		t.Fatalf("ListMigrated = %+v, want abc123 then def456", list)
	}
	if err := st.DeleteMigrated(ctx, "abc123"); err != nil {
		t.Fatalf("DeleteMigrated: %v", err)
	}
	// Deleting an absent record is idempotent.
	if err := st.DeleteMigrated(ctx, "abc123"); err != nil {
		t.Fatalf("DeleteMigrated absent: %v", err)
	}
	list, err = st.ListMigrated(ctx)
	if err != nil {
		t.Fatalf("ListMigrated after delete: %v", err)
	}
	if len(list) != 1 || list[0].AccessKey != "def456" {
		t.Fatalf("ListMigrated after delete = %+v, want only def456", list)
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

// TestConcurrentWriterAndReaderDoNotHitSQLITE_BUSY simulates mfp-server (a reader)
// and mfp-migrate (a writer) running as separate processes against the same state
// file: two independent *Store handles, each with its own connection, hammering the
// database at the same time. Without WAL + busy_timeout, this reliably produces
// "database is locked (5) (SQLITE_BUSY)" on one side or the other.
func TestConcurrentWriterAndReaderDoNotHitSQLITE_BUSY(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.sqlite3")

	writer, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open writer: %v", err)
	}
	defer writer.Close()

	reader, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open reader: %v", err)
	}
	defer reader.Close()

	const n = 200
	errs := make(chan error, 2*n)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			err := writer.MarkMigrated(ctx, MigratedFile{
				AccessKey:   fmt.Sprintf("key-%d", i),
				R2Key:       fmt.Sprintf("legacy/key-%d", i),
				ContentType: "image/png",
				Size:        1,
				MigratedAt:  time.Now().UTC(),
			})
			if err != nil {
				errs <- fmt.Errorf("MarkMigrated(%d): %w", i, err)
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			if _, err := reader.Lookup(ctx, fmt.Sprintf("key-%d", i%10)); err != nil {
				errs <- fmt.Errorf("Lookup(%d): %w", i, err)
			}
		}
	}()

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Error(err)
	}
}
