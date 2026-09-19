// Package driveindex provides read-only access to Misskey's drive_file table.
// It never writes to Misskey's database; misskey-files-proxy's own migration
// progress is tracked separately in internal/state.
package driveindex

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nananek/misskey-files-proxy/internal/localstore"
)

// ErrNotFound is returned when no drive_file row matches the given access key.
var ErrNotFound = errors.New("driveindex: no drive_file matches key")

// Index is a read-only handle to Misskey's Postgres database.
type Index struct {
	pool *pgxpool.Pool
}

// Open connects to Misskey's Postgres database. The DSN's role should be
// granted SELECT on drive_file only (see README for a suggested GRANT).
func Open(ctx context.Context, dsn string) (*Index, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("driveindex: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("driveindex: ping: %w", err)
	}
	return &Index{pool: pool}, nil
}

// Close releases the connection pool.
func (idx *Index) Close() {
	idx.pool.Close()
}

// ResolvedFile is what a caller needs to either serve a storedInternal file locally
// or know why it can't (not stored locally / not found).
type ResolvedFile struct {
	Meta           localstore.FileMeta
	StoredInternal bool
}

// ResolveByKey looks up the drive_file row owning the given accessKey,
// thumbnailAccessKey, or webpublicAccessKey, mirroring
// FileServerFileResolver.resolveFileByAccessKey's lookup (minus the remote/isLink
// handling, which is out of scope for this tool).
func (idx *Index) ResolveByKey(ctx context.Context, key string) (ResolvedFile, error) {
	// thumbnailAccessKey/webpublicAccessKey are frequently NULL (e.g. no thumbnail was
	// generated), and in SQL "NULL = $1" evaluates to NULL rather than false, so these
	// comparisons must be wrapped in COALESCE to get a proper boolean.
	const q = `
		SELECT
			"name",
			"type",
			"storedInternal",
			COALESCE("accessKey" = $1, false) AS is_original,
			COALESCE("thumbnailAccessKey" = $1, false) AS is_thumbnail,
			COALESCE("webpublicAccessKey" = $1, false) AS is_webpublic
		FROM drive_file
		WHERE "accessKey" = $1 OR "thumbnailAccessKey" = $1 OR "webpublicAccessKey" = $1
		LIMIT 1`

	var name, mimeType string
	var storedInternal, isOriginal, isThumbnail, isWebpublic bool

	err := idx.pool.QueryRow(ctx, q, key).Scan(&name, &mimeType, &storedInternal, &isOriginal, &isThumbnail, &isWebpublic)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ResolvedFile{}, ErrNotFound
		}
		return ResolvedFile{}, fmt.Errorf("driveindex: query: %w", err)
	}

	role := localstore.RoleOriginal
	switch {
	case isThumbnail:
		role = localstore.RoleThumbnail
	case isWebpublic:
		role = localstore.RoleWebpublic
	case isOriginal:
		role = localstore.RoleOriginal
	}

	meta := localstore.FileMeta{
		Role: role,
		Name: name,
	}
	if role == localstore.RoleOriginal {
		meta.Mime = localstore.FixMime(mimeType)
	}

	return ResolvedFile{Meta: meta, StoredInternal: storedInternal}, nil
}

// MigrationCandidate is one physical key belonging to a storedInternal=true drive_file
// row, as surfaced to the migrate CLI.
type MigrationCandidate struct {
	DriveFileID string
	Key         string
	Meta        localstore.FileMeta
}

// StoredInternalPage lists up to limit storedInternal=true drive_file rows with
// id > afterID, ordered by id, for paginated migration scans. Misskey's ids are
// lexically sortable, so simple keyset pagination on id works.
func (idx *Index) StoredInternalPage(ctx context.Context, afterID string, limit int) ([]MigrationCandidate, string, error) {
	const q = `
		SELECT "id", "name", "type", "accessKey", "thumbnailAccessKey", "webpublicAccessKey"
		FROM drive_file
		WHERE "storedInternal" = true AND "id" > $1
		ORDER BY "id" ASC
		LIMIT $2`

	rows, err := idx.pool.Query(ctx, q, afterID, limit)
	if err != nil {
		return nil, afterID, fmt.Errorf("driveindex: query page: %w", err)
	}
	defer rows.Close()

	var candidates []MigrationCandidate
	lastID := afterID

	for rows.Next() {
		var id, name, mimeType string
		var accessKey, thumbnailAccessKey, webpublicAccessKey *string

		if err := rows.Scan(&id, &name, &mimeType, &accessKey, &thumbnailAccessKey, &webpublicAccessKey); err != nil {
			return nil, afterID, fmt.Errorf("driveindex: scan: %w", err)
		}
		lastID = id

		if accessKey != nil {
			candidates = append(candidates, MigrationCandidate{
				DriveFileID: id,
				Key:         *accessKey,
				Meta:        localstore.FileMeta{Role: localstore.RoleOriginal, Name: name, Mime: localstore.FixMime(mimeType)},
			})
		}
		if thumbnailAccessKey != nil {
			candidates = append(candidates, MigrationCandidate{
				DriveFileID: id,
				Key:         *thumbnailAccessKey,
				Meta:        localstore.FileMeta{Role: localstore.RoleThumbnail, Name: name},
			})
		}
		if webpublicAccessKey != nil {
			candidates = append(candidates, MigrationCandidate{
				DriveFileID: id,
				Key:         *webpublicAccessKey,
				Meta:        localstore.FileMeta{Role: localstore.RoleWebpublic, Name: name},
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, afterID, fmt.Errorf("driveindex: rows: %w", err)
	}

	return candidates, lastID, nil
}
