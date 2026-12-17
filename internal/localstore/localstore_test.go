package localstore

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestValidKey(t *testing.T) {
	valid := []string{
		"3a4f0b1c-8d2e-4f5a-9b6c-7d8e9f0a1b2c",
		"thumbnail-3a4f0b1c-8d2e-4f5a-9b6c-7d8e9f0a1b2c",
		"webpublic-3a4f0b1c-8d2e-4f5a-9b6c-7d8e9f0a1b2c",
		"abc123",
		"with space.png",
		"percent%2e%2e",
	}
	for _, k := range valid {
		if !ValidKey(k) {
			t.Errorf("ValidKey(%q) = false, want true", k)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"../outside",
		"dir/key",
		`dir\key`,
		"../../../../etc/hostname",
		"nul\x00byte",
		"\xff\xfe",
	}
	for _, k := range invalid {
		if ValidKey(k) {
			t.Errorf("ValidKey(%q) = true, want false", k)
		}
	}
}

func TestStoragePath(t *testing.T) {
	dir := t.TempDir()

	got, err := StoragePath(dir, "abc123")
	if err != nil {
		t.Fatalf("StoragePath: %v", err)
	}
	if want := filepath.Join(dir, "abc123"); got != want {
		t.Errorf("StoragePath = %q, want %q", got, want)
	}

	for _, k := range []string{"../outside", "dir/key", `dir\key`, "..", "", "\xff"} {
		if _, err := StoragePath(dir, k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("StoragePath(%q) err = %v, want ErrInvalidKey", k, err)
		}
	}
}

func TestRenameWithSuffix(t *testing.T) {
	cases := []struct {
		filename, suffix, ext, want string
	}{
		{"avatar.png", "-thumb", ".webp", "avatar-thumb.webp"},
		{"IMG_1234.JPEG", "-web", ".png", "IMG_1234-web.png"},
		{"noext", "-thumb", ".webp", "noext-thumb.webp"},
		{"archive.tar.gz", "-thumb", ".webp", "archive.tar-thumb.webp"},
	}
	for _, c := range cases {
		got := RenameWithSuffix(c.filename, c.suffix, c.ext)
		if got != c.want {
			t.Errorf("RenameWithSuffix(%q, %q, %q) = %q, want %q", c.filename, c.suffix, c.ext, got, c.want)
		}
	}
}

func TestSafeContentType(t *testing.T) {
	if got := SafeContentType("image/webp"); got != "image/webp" {
		t.Errorf("expected browser-safe type to pass through, got %q", got)
	}
	if got := SafeContentType("application/x-executable"); got != "application/octet-stream" {
		t.Errorf("expected unsafe type to be downgraded, got %q", got)
	}
}

func TestFixMime(t *testing.T) {
	cases := map[string]string{
		"audio/x-flac":   "audio/flac",
		"audio/vnd.wave": "audio/wav",
		"image/png":      "image/png",
	}
	for in, want := range cases {
		if got := FixMime(in); got != want {
			t.Errorf("FixMime(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContentDispositionASCII(t *testing.T) {
	got := ContentDisposition("inline", "photo.png")
	want := `inline; filename="photo.png"`
	if got != want {
		t.Errorf("ContentDisposition = %q, want %q", got, want)
	}
}

func TestContentDispositionUnicodeFallback(t *testing.T) {
	got := ContentDisposition("inline", "写真.png")
	want := `inline; filename="__.png"; filename*=UTF-8''%E5%86%99%E7%9C%9F.png`
	if got != want {
		t.Errorf("ContentDisposition = %q, want %q", got, want)
	}
}

func TestContentDispositionQuoteAndBackslashSanitized(t *testing.T) {
	got := ContentDisposition("inline", `evil".png`)
	// The fallback regex strips characters outside [\w.-], including the quote,
	// so the quoted-string form can never break out of its quotes.
	want := `inline; filename="evil_.png"; filename*=UTF-8''evil%22.png`
	if got != want {
		t.Errorf("ContentDisposition = %q, want %q", got, want)
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

// A key whose entry is a symbolic link is refused wherever the link points,
// whether the target is written relative or absolute and whether it stays
// inside filesDir or leaves it.
func TestOpenStoredFileConfinesLinksToFilesDir(t *testing.T) {
	filesDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFile(t, outside, "outside")
	writeFile(t, filepath.Join(filesDir, "real-key"), "inside")

	symlink(t, outside, filepath.Join(filesDir, "absolute-outside-key"))
	symlink(t, filepath.Join("..", filepath.Base(filepath.Dir(outside)), "outside.txt"), filepath.Join(filesDir, "relative-outside-key"))
	symlink(t, "real-key", filepath.Join(filesDir, "inside-key"))
	symlink(t, outside, filepath.Join(filesDir, "chain-target-key"))
	symlink(t, "chain-target-key", filepath.Join(filesDir, "chain-key"))

	for _, key := range []string{"absolute-outside-key", "relative-outside-key", "inside-key", "chain-key"} {
		f, err := OpenStoredFile(filesDir, key)
		if err == nil {
			f.Close()
			t.Errorf("OpenStoredFile(%q) succeeded, want refusal", key)
		}
	}

	for _, key := range []string{"real-key"} {
		f, err := OpenStoredFile(filesDir, key)
		if err != nil {
			t.Fatalf("OpenStoredFile(%q): %v", key, err)
		}
		body, err := io.ReadAll(f)
		f.Close()
		if err != nil || string(body) != "inside" {
			t.Errorf("OpenStoredFile(%q) body = %q, err = %v", key, body, err)
		}
	}

	if _, err := OpenStoredFile(filesDir, "missing-key"); !os.IsNotExist(err) {
		t.Errorf("missing key err = %v, want not-exist", err)
	}
}

// Directories and links to directories are not served as files.
func TestOpenStoredFileRefusesNonRegularFiles(t *testing.T) {
	filesDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(filesDir, "dir-key"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink(t, "dir-key", filepath.Join(filesDir, "dir-link-key"))

	for _, key := range []string{"dir-key", "dir-link-key"} {
		f, err := OpenStoredFile(filesDir, key)
		if err == nil {
			f.Close()
			t.Errorf("OpenStoredFile(%q) succeeded, want ErrNotRegularFile", key)
		} else if !errors.Is(err, ErrNotRegularFile) {
			t.Errorf("OpenStoredFile(%q) err = %v, want ErrNotRegularFile", key, err)
		}
	}
}

// ServeStoredFile answers a refused key with an error and writes nothing, so the
// caller can fall back to its not-found response.
func TestServeStoredFileRefusesOutsideLink(t *testing.T) {
	filesDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFile(t, outside, "outside")
	symlink(t, outside, filepath.Join(filesDir, "link-key"))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/files/link-key", nil)
	err := ServeStoredFile(rr, req, filesDir, "link-key", FileMeta{Role: RoleOriginal, Name: "x.txt", Mime: "text/plain"})
	if err == nil {
		t.Fatal("ServeStoredFile succeeded, want refusal")
	}
	if rr.Body.Len() != 0 {
		t.Errorf("body = %q, want nothing written", rr.Body.String())
	}
}
