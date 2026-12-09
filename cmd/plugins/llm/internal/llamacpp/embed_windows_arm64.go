package llamacpp

import "embed"

//go:embed all:bin/windows-arm64
var files embed.FS

const platform = "windows-arm64"
