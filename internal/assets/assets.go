// Package assets embeds the tiny placeholder image served for unknown keys and
// for /files/app-default.jpg, so the binary has no runtime dependency on external files.
package assets

import _ "embed"

//go:embed placeholder.png
var Placeholder []byte
