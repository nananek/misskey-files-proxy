package localstore

import (
	"errors"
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
