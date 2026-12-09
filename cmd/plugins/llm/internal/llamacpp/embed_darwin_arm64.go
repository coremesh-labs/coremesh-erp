package llamacpp

import "embed"

//go:embed all:bin/darwin-arm64
var files embed.FS

const platform = "darwin-arm64"
