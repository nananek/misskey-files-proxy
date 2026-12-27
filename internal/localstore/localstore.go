// Package localstore serves files straight out of Misskey's ./files directory
// (storedInternal drive files), replicating the relevant parts of Misskey's own
// packages/backend/src/server/file/* response behavior: MIME allow-listing,
// filename derivation for thumbnail/webpublic variants, Content-Disposition
// encoding and Range support.
package localstore

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gabriel-vasile/mimetype"
)

// ErrInvalidKey is returned by StoragePath when a key cannot be one of Misskey's
// physical access keys.
var ErrInvalidKey = errors.New("localstore: invalid storage key")

// ErrNotRegularFile is returned by OpenStoredFile when the entry for a key exists
// but is not a regular file (a directory, device, FIFO, or a link to one).
var ErrNotRegularFile = errors.New("localstore: not a regular file")

// ValidKey reports whether key is a plausible Misskey physical key (an
// accessKey, thumbnailAccessKey, or webpublicAccessKey): a single, non-empty
// path element with no separators and no NUL.
//
// Misskey generates every one of these as randomUUID(), optionally prefixed
// with "thumbnail-"/"webpublic-", so no legitimate key contains "/", "\", or
// NUL. Rejecting anything else keeps a poisoned drive_file row from making the
// server or migrate read outside filesDir, and keeps invalid UTF-8/NUL out of
// the Postgres query (which would otherwise reject it with SQLSTATE 22021).
func ValidKey(key string) bool {
	if key == "" || key == "." || key == ".." {
		return false
	}
	if !utf8.ValidString(key) {
		return false
	}
	return !strings.ContainsAny(key, "\x00/\\")
}

// StoragePath returns the on-disk path of key under filesDir. It refuses keys
// that are not a single path element (see ValidKey), so the returned path is
// always a direct child of filesDir.
func StoragePath(filesDir, key string) (string, error) {
	if !ValidKey(key) {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return filepath.Join(filesDir, key), nil
}

// Role identifies which of the up-to-three physical files a drive_file row owns.
type Role string

const (
	RoleOriginal  Role = "original"
	RoleThumbnail Role = "thumbnail"
	RoleWebpublic Role = "webpublic"
)

// FileMeta is what the caller resolves from Misskey's drive_file table for a single
// physical key before handing off to ServeStoredFile.
type FileMeta struct {
	Role Role
	// Name is drive_file.name (the original filename as uploaded by the user).
	Name string
	// Mime is only meaningful for RoleOriginal: drive_file.type, after FixMime.
	// Thumbnail/webpublic variants have no stored MIME in Misskey's schema and are
	// sniffed from file content instead.
	Mime string
}

// browserSafeMimeTypes mirrors packages/backend/src/const.ts FILE_TYPE_BROWSERSAFE.
// Anything not in this list is served as application/octet-stream, same as Misskey.
var browserSafeMimeTypes = map[string]bool{
	"image/png":       true,
	"image/gif":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"image/avif":      true,
	"image/apng":      true,
	"image/bmp":       true,
	"image/tiff":      true,
	"image/x-icon":    true,
	"audio/opus":      true,
	"video/ogg":       true,
	"audio/ogg":       true,
	"application/ogg": true,
	"video/quicktime": true,
	"video/mp4":       true,
	"audio/mp4":       true,
	"video/x-m4v":     true,
	"audio/x-m4a":     true,
	"video/3gpp":      true,
	"video/3gpp2":     true,
	"video/mpeg":      true,
	"audio/mpeg":      true,
	"video/webm":      true,
	"audio/webm":      true,
	"audio/aac":       true,
	"audio/flac":      true,
	"audio/wav":       true,
	"audio/x-flac":    true,
	"audio/vnd.wave":  true,
}

// SafeContentType mirrors FileServerUtils.ts getSafeContentType.
func SafeContentType(mimeType string) string {
	if browserSafeMimeTypes[mimeType] {
		return mimeType
	}
	return "application/octet-stream"
}

// FixMime mirrors FileInfoService.fixMime: a couple of legacy MIME aliases
// misskey-dev/misskey#10686 normalizes on read.
func FixMime(mimeType string) string {
	switch mimeType {
	case "audio/x-flac":
		return "audio/flac"
	case "audio/vnd.wave":
		return "audio/wav"
	default:
		return mimeType
	}
}

// RenameWithSuffix mirrors the `rename` npm package call in FileServerDriveHandler.ts
// used to derive the download filename for thumbnail/webpublic variants: it replaces
// the extension outright (unconditionally) and inserts a suffix before it, e.g.
// RenameWithSuffix("photo.png", "-thumb", ".webp") -> "photo-thumb.webp".
func RenameWithSuffix(filename, suffix, extWithDot string) string {
	ext := filepath.Ext(filename)
	name := strings.TrimSuffix(filename, ext)
	return name + suffix + extWithDot
}

// DetectFile sniffs the MIME type and extension of an already-open file from its
// content (magic bytes), mirroring FileInfoService.detectType as used for
// thumbnail/webpublic variants, which Misskey does not store a MIME type for.
// It reads from the file's current offset; callers must seek back to 0 afterwards
// if they intend to also stream the body.
func DetectFile(f *os.File) (mimeType string, extWithDot string, err error) {
	mtype, err := mimetype.DetectReader(f)
	if err != nil {
		return "", "", err
	}
	full := mtype.String()
	if idx := strings.IndexByte(full, ';'); idx >= 0 {
		full = full[:idx]
	}
	return strings.TrimSpace(full), mtype.Extension(), nil
}

// nonTokenRe matches any character content-disposition's ASCII fallback must not contain,
// mirroring the `filename.replace(/[^\w.-]/g, '_')` fallback computed in misc/content-disposition.ts.
var nonTokenRe = regexp.MustCompile(`[^\w.-]`)

// attrCharRe matches RFC 5987 attr-char; everything else must be percent-encoded.
var attrCharRe = regexp.MustCompile(`^[A-Za-z0-9!#$&+\-.^_` + "`" + `|~]$`)

// ContentDisposition builds a Content-Disposition header value equivalent to the
// `content-disposition` npm package as used by misc/content-disposition.ts: an ASCII
// fallback filename plus, when the real filename contains non-ASCII/reserved
// characters, an RFC 5987 filename* extended parameter.
func ContentDisposition(dispositionType, filename string) string {
	fallback := nonTokenRe.ReplaceAllString(filename, "_")

	var b strings.Builder
	b.WriteString(dispositionType)
	b.WriteString(`; filename="`)
	b.WriteString(fallback)
	b.WriteString(`"`)

	if fallback != filename {
		b.WriteString(`; filename*=UTF-8''`)
		b.WriteString(rfc5987Encode(filename))
	}

	return b.String()
}

func rfc5987Encode(s string) string {
	var b strings.Builder
	for _, r := range []byte(s) {
		c := string(r)
		if attrCharRe.MatchString(c) {
			b.WriteString(c)
		} else {
			b.WriteString("%")
			b.WriteString(strings.ToUpper(hexByte(r)))
		}
	}
	return b.String()
}

func hexByte(b byte) string {
	const hex = "0123456789abcdef"
	return string([]byte{hex[b>>4], hex[b&0x0f]})
}

// ResolveHeaders determines the Content-Type and Content-Disposition filename for a
// stored file, matching what Misskey's own FileServerDriveHandler would send for the
// `stored` (non-remote) case. For thumbnail/webpublic roles it sniffs f's content
// (Misskey has no stored MIME type for these derivatives) and always leaves f
// positioned at offset 0 afterwards, win or lose, so callers can stream it right away.
func ResolveHeaders(f *os.File, meta FileMeta) (contentType, dispositionName string, err error) {
	if meta.Role == RoleOriginal {
		return SafeContentType(meta.Mime), meta.Name, nil
	}

	detectedMime, detectedExt, derr := DetectFile(f)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	if derr != nil || detectedMime == "" {
		detectedMime = "application/octet-stream"
		detectedExt = ".unknown"
	}

	suffix := "-web"
	if meta.Role == RoleThumbnail {
		suffix = "-thumb"
	}
	return SafeContentType(detectedMime), RenameWithSuffix(meta.Name, suffix, detectedExt), nil
}

// OpenStoredFile opens the physical file for key under filesDir. The open is
// confined to filesDir via os.Root, and a symbolic link stored under a key is
// refused rather than followed wherever it points: Misskey writes drive files
// as regular files, so a link under a key is never one of its own. Anything
// that is not a regular file is refused too. Callers get the same not-exist
// error as os.Open for a missing key.
func OpenStoredFile(filesDir, key string) (*os.File, error) {
	if !ValidKey(key) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	root, err := os.OpenRoot(filesDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	// Refuse non-regular entries before opening: opening a FIFO or device could
	// block or have side effects.
	info, err := root.Lstat(key)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q", ErrNotRegularFile, key)
	}

	// O_NONBLOCK keeps a swap to a FIFO between the check and the open from
	// blocking; it has no effect on reads from a regular file.
	f, err := root.OpenFile(key, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	// The entry could have been swapped between the check above and the open;
	// confirm what was actually opened is the same regular file.
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		f.Close()
		return nil, fmt.Errorf("%w: %q", ErrNotRegularFile, key)
	}
	return f, nil
}

// ServeStoredFile streams a storedInternal drive file (original, thumbnail, or
// webpublic variant) straight from filesDir/key, setting the same headers Misskey's
// own FileServerDriveHandler would for the `stored` (non-remote) case, and delegating
// Range/If-Range/HEAD handling to net/http's ServeContent.
//
// It returns an error when the physical file cannot be served: missing
// (os.ErrNotExist), not a regular file or a symbolic link (ErrNotRegularFile),
// or any other filesystem error (e.g. EACCES/EIO). Callers should map only
// os.ErrNotExist and ErrNotRegularFile to not-found and treat other errors as
// server errors.
func ServeStoredFile(w http.ResponseWriter, r *http.Request, filesDir, key string, meta FileMeta) error {
	f, err := OpenStoredFile(filesDir, key)
	if err != nil {
		return err
	}
	defer f.Close()

	contentType, dispositionName, err := ResolveHeaders(f, meta)
	if err != nil {
		return err
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "max-age=31536000, immutable")
	w.Header().Set("Content-Disposition", ContentDisposition("inline", dispositionName))

	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}
