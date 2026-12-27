// Command migrate scans Misskey's drive_file table for storedInternal=true rows,
// uploads their physical files to R2, and records progress in the local SQLite
// state store. It is safe to re-run: keys already recorded as migrated are skipped.
//
// It never deletes local files or touches Misskey's database; freeing disk space is
// a deliberate, separate step left to the operator once migrated copies are verified.
// It does delete R2 objects (and their state records) for keys whose drive_file row
// has disappeared.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/nananek/misskey-files-proxy/internal/config"
	"github.com/nananek/misskey-files-proxy/internal/driveindex"
	"github.com/nananek/misskey-files-proxy/internal/localstore"
	"github.com/nananek/misskey-files-proxy/internal/r2"
	"github.com/nananek/misskey-files-proxy/internal/state"
)

type keyLookup interface {
	ResolveByKey(ctx context.Context, key string) (driveindex.ResolvedFile, error)
}

type migrationState interface {
	ListMigrated(ctx context.Context) ([]state.MigratedFile, error)
	DeleteMigrated(ctx context.Context, accessKey string) error
}

type objectDeleter interface {
	DeleteObject(ctx context.Context, key string) error
}

func main() {
	configPath := flag.String("config", "config.yaml", "path to config file")
	dryRun := flag.Bool("dry-run", false, "list what would be migrated or pruned without changing R2 or state")
	pageSize := flag.Int("page-size", 200, "how many drive_file rows to scan per Postgres page")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load config", "err", err)
		os.Exit(1)
	}

	ctx := context.Background()

	idx, err := driveindex.Open(ctx, cfg.Postgres.DSN)
	if err != nil {
		logger.Error("open drive index", "err", err)
		os.Exit(1)
	}
	defer idx.Close()

	st, err := state.Open(cfg.StatePath)
	if err != nil {
		logger.Error("open state store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	var r2Client *r2.Client
	if !*dryRun {
		r2Client, err = r2.New(cfg.R2)
		if err != nil {
			logger.Error("init r2 client", "err", err)
			os.Exit(1)
		}
	}

	var scanned, uploaded, skipped, missing int
	afterID := ""

	for {
		candidates, lastID, err := idx.StoredInternalPage(ctx, afterID, *pageSize)
		if err != nil {
			logger.Error("scan drive_file page", "err", err)
			os.Exit(1)
		}
		if len(candidates) == 0 {
			break
		}

		for _, c := range candidates {
			scanned++

			existing, err := st.Lookup(ctx, c.Key)
			if err != nil {
				logger.Error("state lookup", "key", c.Key, "err", err)
				os.Exit(1)
			}
			if existing != nil {
				skipped++
				continue
			}

			if err := migrateOne(ctx, cfg.FilesDir, r2Client, st, c, *dryRun, logger); err != nil {
				if os.IsNotExist(err) {
					logger.Warn("physical file missing on disk, skipping", "key", c.Key, "driveFileId", c.DriveFileID)
					missing++
					continue
				}
				logger.Error("migrate key failed", "key", c.Key, "driveFileId", c.DriveFileID, "err", err)
				os.Exit(1)
			}
			uploaded++
		}

		afterID = lastID
	}

	pruned, err := reconcileDeleted(ctx, idx, st, r2Client, *dryRun, logger)
	if err != nil {
		logger.Error("reconcile migrated objects failed", "err", err)
		os.Exit(1)
	}

	logger.Info("migration pass complete",
		"scanned", scanned, "uploaded", uploaded, "alreadyMigrated", skipped, "missingOnDisk", missing,
		"pruned", pruned, "dryRun", *dryRun)
}

// reconcileDeleted deletes R2 objects (and their state records) for migrated
// keys that no longer appear in any drive_file row. A database error other than
// "not found" is treated as unknown and leaves the object alone so a transient
// Postgres outage cannot wipe live files.
func reconcileDeleted(ctx context.Context, idx keyLookup, st migrationState, r2Client objectDeleter, dryRun bool, logger *slog.Logger) (int, error) {
	records, err := st.ListMigrated(ctx)
	if err != nil {
		return 0, err
	}

	deleted := 0
	for _, rec := range records {
		_, err := idx.ResolveByKey(ctx, rec.AccessKey)
		if err == nil {
			continue
		}
		if !errors.Is(err, driveindex.ErrNotFound) {
			logger.Warn("drive index lookup failed during reconcile, keeping migrated object", "key", rec.AccessKey, "err", err)
			continue
		}

		if dryRun {
			logger.Info("would delete migrated object for removed drive_file key", "key", rec.AccessKey, "r2Key", rec.R2Key)
			deleted++
			continue
		}

		if err := r2Client.DeleteObject(ctx, rec.R2Key); err != nil {
			return deleted, fmt.Errorf("delete r2 object for key %q: %w", rec.AccessKey, err)
		}
		if err := st.DeleteMigrated(ctx, rec.AccessKey); err != nil {
			return deleted, err
		}
		logger.Info("deleted migrated object for removed drive_file key", "key", rec.AccessKey, "r2Key", rec.R2Key)
		deleted++
	}
	return deleted, nil
}

func migrateOne(ctx context.Context, filesDir string, r2Client *r2.Client, st *state.Store, c driveindex.MigrationCandidate, dryRun bool, logger *slog.Logger) error {
	// OpenStoredFile refuses keys that are not a single path element and links
	// that lead outside filesDir; fail loudly instead of uploading whatever is
	// there.
	f, err := localstore.OpenStoredFile(filesDir, c.Key)
	if err != nil {
		return err
	}
	defer f.Close()

	contentType, dispositionName, err := localstore.ResolveHeaders(f, c.Meta)
	if err != nil {
		return err
	}

	info, err := f.Stat()
	if err != nil {
		return err
	}

	if dryRun {
		logger.Info("would migrate", "key", c.Key, "role", c.Meta.Role, "contentType", contentType, "size", info.Size())
		return nil
	}

	r2Key := r2Client.ObjectKey(c.Key)
	if err := r2Client.Upload(ctx, r2.UploadParams{
		Key:                r2Key,
		Body:               f,
		ContentType:        contentType,
		ContentDisposition: localstore.ContentDisposition("inline", dispositionName),
	}); err != nil {
		return err
	}

	return st.MarkMigrated(ctx, state.MigratedFile{
		AccessKey:   c.Key,
		R2Key:       r2Key,
		ContentType: contentType,
		Size:        info.Size(),
		MigratedAt:  time.Now().UTC(),
	})
}
