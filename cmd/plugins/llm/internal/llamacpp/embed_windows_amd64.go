package llamacpp

import "embed"

//go:embed all:bin/windows-amd64
var files embed.FS

const platform = "windows-amd64"
