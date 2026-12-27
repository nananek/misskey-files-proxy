package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/driveindex"
	"github.com/nananek/misskey-files-proxy/internal/state"
)

type fakeKeyLookup struct {
	existing map[string]bool
	errs     map[string]error
}

func (f fakeKeyLookup) ResolveByKey(_ context.Context, key string) (driveindex.ResolvedFile, error) {
	if err := f.errs[key]; err != nil {
		return driveindex.ResolvedFile{}, err
	}
	if f.existing[key] {
		return driveindex.ResolvedFile{}, nil
	}
	return driveindex.ResolvedFile{}, driveindex.ErrNotFound
}

type fakeState struct {
	records   []state.MigratedFile
	listErr   error
	deleteErr error
}

func (f *fakeState) ListMigrated(context.Context) ([]state.MigratedFile, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]state.MigratedFile(nil), f.records...), nil
}

func (f *fakeState) DeleteMigrated(_ context.Context, accessKey string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	kept := f.records[:0]
	for _, rec := range f.records {
		if rec.AccessKey != accessKey {
			kept = append(kept, rec)
		}
	}
	f.records = kept
	return nil
}

type fakeDeleter struct {
	deleted []string
	err     error
}

func (f *fakeDeleter) DeleteObject(_ context.Context, key string) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, key)
	return nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestReconcileDeletedObjects(t *testing.T) {
	now := time.Now().UTC()
	st := &fakeState{records: []state.MigratedFile{
		{AccessKey: "live", R2Key: "legacy/live", MigratedAt: now},
		{AccessKey: "removed", R2Key: "legacy/removed", MigratedAt: now},
		{AccessKey: "unknown-db-error", R2Key: "legacy/unknown-db-error", MigratedAt: now},
	}}
	idx := fakeKeyLookup{
		existing: map[string]bool{"live": true},
		errs:     map[string]error{"unknown-db-error": errors.New("connection refused")},
	}
	del := &fakeDeleter{}

	n, err := reconcileDeleted(context.Background(), idx, st, del, false, testLogger())
	if err != nil {
		t.Fatalf("reconcileDeleted: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted count = %d, want 1", n)
	}
	if len(del.deleted) != 1 || del.deleted[0] != "legacy/removed" {
		t.Errorf("deleted R2 keys = %v, want [legacy/removed]", del.deleted)
	}
	if len(st.records) != 2 {
		t.Fatalf("remaining state records = %+v, want live and unknown-db-error", st.records)
	}
	for _, rec := range st.records {
		if rec.AccessKey == "removed" {
			t.Error("removed key still present in state")
		}
	}
}

func TestReconcileDeletedDryRunChangesNothing(t *testing.T) {
	st := &fakeState{records: []state.MigratedFile{
		{AccessKey: "removed", R2Key: "legacy/removed"},
	}}
	del := &fakeDeleter{}

	n, err := reconcileDeleted(context.Background(), fakeKeyLookup{}, st, nil, true, testLogger())
	if err != nil {
		t.Fatalf("reconcileDeleted dry run: %v", err)
	}
	if n != 1 {
		t.Errorf("would-delete count = %d, want 1", n)
	}
	if len(del.deleted) != 0 {
		t.Errorf("dry run deleted R2 keys: %v", del.deleted)
	}
	if len(st.records) != 1 {
		t.Errorf("dry run changed state: %+v", st.records)
	}
}

func TestReconcileDeletedKeepsStateOnR2Failure(t *testing.T) {
	st := &fakeState{records: []state.MigratedFile{
		{AccessKey: "removed", R2Key: "legacy/removed"},
	}}
	del := &fakeDeleter{err: errors.New("r2 down")}

	if _, err := reconcileDeleted(context.Background(), fakeKeyLookup{}, st, del, false, testLogger()); err == nil {
		t.Fatal("reconcileDeleted succeeded, want error")
	}
	if len(st.records) != 1 {
		t.Errorf("state record removed despite R2 failure: %+v", st.records)
	}
}
