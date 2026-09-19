package localstore

import "testing"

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
