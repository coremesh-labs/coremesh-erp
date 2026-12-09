package llamacpp

import "embed"

//go:embed all:bin/linux-amd64
var files embed.FS

const platform = "linux-amd64"
