//go:build !((linux || darwin || windows) && (amd64 || arm64))

package llamacpp

import "embed"

var files embed.FS

const platform = ""
