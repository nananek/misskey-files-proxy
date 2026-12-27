// Package state tracks, in a local SQLite database owned entirely by
// misskey-files-proxy, which physical keys have already been migrated to R2.
// It is intentionally separate from Misskey's own Postgres database: this tool
// never writes to drive_file, and this store is never read by Misskey.
package state

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// MigratedFile is one physical key (an accessKey/thumbnailAccessKey/webpublicAccessKey
// value) that has already been uploaded to R2.
type MigratedFile struct {
	AccessKey   string
	R2Key       string
	ContentType string
	Size        int64
	MigratedAt  time.Time
}

// Store is a handle to the SQLite migration-state database.
type Store struct {
	db *sql.DB
}

// Open opens (creating if necessary) the SQLite database at path and ensures its schema exists.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("state: open: %w", err)
	}
	// mfp-server and mfp-migrate are separate OS processes, each opening this same
	// file independently: SetMaxOpenConns(1) only serializes access *within* one
	// process's pool, so it does nothing about the other process's connection.
	// WAL lets the server's readers proceed without blocking on migrate's writer
	// (and vice versa) in the common case, and busy_timeout makes any connection
	// that still hits a lock (e.g. mid-checkpoint) retry for a while instead of
	// failing immediately with SQLITE_BUSY, which otherwise surfaces to an HTTP
	// client as a 500 while a migration batch is running.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: set journal_mode: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: set busy_timeout: %w", err)
	}

	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS migrated_files (
			access_key   TEXT PRIMARY KEY,
			r2_key       TEXT NOT NULL,
			content_type TEXT NOT NULL,
			size         INTEGER NOT NULL,
			migrated_at  TIMESTAMP NOT NULL
		)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: migrate schema: %w", err)
	}

	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	return s.db.Close()
}

// Lookup returns the migration record for accessKey, or (nil, nil) if it hasn't been migrated yet.
func (s *Store) Lookup(ctx context.Context, accessKey string) (*MigratedFile, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT access_key, r2_key, content_type, size, migrated_at
		FROM migrated_files WHERE access_key = ?`, accessKey)

	var rec MigratedFile
	if err := row.Scan(&rec.AccessKey, &rec.R2Key, &rec.ContentType, &rec.Size, &rec.MigratedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("state: lookup: %w", err)
	}
	return &rec, nil
}

// MarkMigrated records that accessKey's bytes now live in R2 at r2Key. It is
// idempotent: re-migrating the same key overwrites the existing record.
func (s *Store) MarkMigrated(ctx context.Context, rec MigratedFile) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO migrated_files (access_key, r2_key, content_type, size, migrated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(access_key) DO UPDATE SET
			r2_key = excluded.r2_key,
			content_type = excluded.content_type,
			size = excluded.size,
			migrated_at = excluded.migrated_at`,
		rec.AccessKey, rec.R2Key, rec.ContentType, rec.Size, rec.MigratedAt)
	if err != nil {
		return fmt.Errorf("state: mark migrated: %w", err)
	}
	return nil
}

// ListMigrated returns every migration record, ordered by access key.
func (s *Store) ListMigrated(ctx context.Context) ([]MigratedFile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT access_key, r2_key, content_type, size, migrated_at
		FROM migrated_files ORDER BY access_key`)
	if err != nil {
		return nil, fmt.Errorf("state: list migrated: %w", err)
	}
	defer rows.Close()

	var records []MigratedFile
	for rows.Next() {
		var rec MigratedFile
		if err := rows.Scan(&rec.AccessKey, &rec.R2Key, &rec.ContentType, &rec.Size, &rec.MigratedAt); err != nil {
			return nil, fmt.Errorf("state: scan migrated: %w", err)
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list migrated rows: %w", err)
	}
	return records, nil
}

// DeleteMigrated removes the migration record for accessKey. It is idempotent:
// deleting a key that is not recorded succeeds.
func (s *Store) DeleteMigrated(ctx context.Context, accessKey string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM migrated_files WHERE access_key = ?`, accessKey)
	if err != nil {
		return fmt.Errorf("state: delete migrated: %w", err)
	}
	return nil
}
