package llamacpp

import "embed"

//go:embed all:bin/linux-arm64
var files embed.FS

const platform = "linux-arm64"
